package desktop

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

const localChangesDetected = "Local changes detected"

// folderMonitor belongs to the desktop window. It only receives local file
// notifications and has no reference to the sync engine.
type folderMonitor struct {
	watches map[string]*directoryWatch
}

func (m *folderMonitor) reconcile(pairs []core.PairView) {
	if m.watches == nil {
		m.watches = make(map[string]*directoryWatch)
	}
	wanted := make(map[string]string, len(pairs))
	filters := make(map[string]*config.Filter, len(pairs))
	for _, p := range pairs {
		if p.MonitorLocal && !p.Disabled {
			wanted[p.ID] = p.Local
			filters[p.ID], _ = config.NewFilter(p.Include, p.Ignore)
		}
	}
	for id, watch := range m.watches {
		if wanted[id] != watch.path {
			watch.stop()
			delete(m.watches, id)
		}
	}
	for id, path := range wanted {
		if m.watches[id] == nil {
			m.watches[id] = startDirectoryWatch(path)
		}
		m.watches[id].filter.Store(filters[id])
	}
}

func (m *folderMonitor) stop() {
	for _, watch := range m.watches {
		watch.stop()
	}
	m.watches = nil
}

type directoryWatch struct {
	path      string
	mu        sync.Mutex
	stopEvent windows.Handle
	done      chan struct{}

	armed             atomic.Bool
	changed           atomic.Bool
	failure           atomic.Pointer[string]
	removed           chan string
	notificationsLost atomic.Bool
	events            atomic.Uint64 // batches with a relevant change
	filter            atomic.Pointer[config.Filter]
	lastEvent         atomic.Int64 // UnixNano of the latest such batch
}

func startDirectoryWatch(path string) *directoryWatch {
	w := &directoryWatch{path: path, done: make(chan struct{}), removed: make(chan string, 256)}
	stop, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		w.setError(err)
		close(w.done)
		return w
	}
	w.stopEvent = stop
	go func() {
		defer close(w.done)
		defer func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			windows.CloseHandle(stop)
			w.stopEvent = 0
		}()
		if err := w.listen(stop); err != nil {
			w.setError(err)
		}
	}()
	return w
}

func (w *directoryWatch) setError(err error) {
	text := err.Error()
	w.failure.Store(&text)
}

func (w *directoryWatch) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopEvent != 0 {
		windows.SetEvent(w.stopEvent)
	}
}

func (w *directoryWatch) listen(stop windows.Handle) error {
	volume := filepath.VolumeName(w.path)
	const uncPrefix = "\\\\"
	const longPrefix = "\\\\?\\"
	if strings.HasPrefix(volume, uncPrefix) && (!strings.HasPrefix(volume, longPrefix) ||
		strings.HasPrefix(strings.ToUpper(volume), longPrefix+"UNC\\")) {
		return errors.New("folder monitoring is available for local drives")
	}
	root, err := windows.UTF16PtrFromString(volume + string(filepath.Separator))
	if err != nil {
		return err
	}
	if windows.GetDriveType(root) == windows.DRIVE_REMOTE {
		return errors.New("folder monitoring is available for local drives")
	}
	name, err := windows.UTF16PtrFromString(w.path)
	if err != nil {
		return err
	}
	dir, err := windows.CreateFile(name, windows.FILE_LIST_DIRECTORY,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(dir)

	ready, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(ready)
	handles := []windows.Handle{stop, ready}
	buf := new([16 * 1024]byte)
	request := &windows.Overlapped{HEvent: ready}

	// Windows retains both pointers until the asynchronous request completes.
	var memory runtime.Pinner
	memory.Pin(buf)
	memory.Pin(request)
	defer memory.Unpin()

	const mask = windows.FILE_NOTIFY_CHANGE_FILE_NAME | windows.FILE_NOTIFY_CHANGE_DIR_NAME |
		windows.FILE_NOTIFY_CHANGE_SIZE | windows.FILE_NOTIFY_CHANGE_LAST_WRITE
	for {
		if event, _ := windows.WaitForSingleObject(stop, 0); event == windows.WAIT_OBJECT_0 {
			return nil
		}
		if err := windows.ResetEvent(ready); err != nil {
			return err
		}
		*request = windows.Overlapped{HEvent: ready}
		if err := windows.ReadDirectoryChanges(dir, &buf[0], uint32(len(buf)), true, mask, nil, request, 0); err != nil && !errors.Is(err, windows.ERROR_IO_PENDING) {
			return err
		}
		w.armed.Store(true)
		event, err := windows.WaitForMultipleObjects(handles, false, windows.INFINITE)
		if err != nil || event != windows.WAIT_OBJECT_0+1 {
			// Wait for cancellation before releasing the buffer or directory.
			windows.CancelIoEx(dir, request)
			var discarded uint32
			windows.GetOverlappedResult(dir, request, &discarded, true)
			return err
		}
		var size uint32
		err = windows.GetOverlappedResult(dir, request, &size, false)
		if errors.Is(err, windows.ERROR_NOTIFY_ENUM_DIR) {
			w.markChanged()
			w.notificationsLost.Store(true)
			continue
		}
		if err != nil {
			return err
		}
		if size == 0 || size > uint32(len(buf)) {
			w.markChanged()
			w.notificationsLost.Store(true)
			continue
		}
		changed, valid := visitSyncChanges(buf[:size], w.recordRemoval, w.filtered)
		if changed || !valid {
			w.markChanged()
		}
		if !valid {
			w.notificationsLost.Store(true)
		}
	}
}

// Windows returns a chain of FILE_NOTIFY_INFORMATION records with UTF-16
// relative paths. An overflow or unreadable record can still signal a change.
func visitSyncChanges(data []byte, removed func(string), filtered func(string) bool) (changed, valid bool) {
	const header = 12
	for len(data) >= header {
		next := int(binary.LittleEndian.Uint32(data))
		length := int(binary.LittleEndian.Uint32(data[8:]))
		if length <= 0 || length%2 != 0 || length > len(data)-header {
			return changed, false
		}
		chars := make([]uint16, length/2)
		for i := range chars {
			chars[i] = binary.LittleEndian.Uint16(data[header+2*i:])
		}
		name := string(utf16.Decode(chars))
		ignored := false
		for _, part := range strings.Split(name, "\\") {
			if core.IsIgnoredSyncName(part) {
				ignored = true
				break
			}
		}
		if !ignored && !filtered(filepath.ToSlash(name)) {
			changed = true
			if binary.LittleEndian.Uint32(data[4:]) == windows.FILE_ACTION_REMOVED {
				removed(filepath.ToSlash(name))
			}
		}
		if next == 0 {
			return changed, true
		}
		if next < header+length || next > len(data)-header {
			return changed, false
		}
		data = data[next:]
	}
	return changed, false
}

func (w *directoryWatch) markChanged() {
	w.changed.Store(true)
	w.lastEvent.Store(time.Now().UnixNano())
	w.events.Add(1)
}

func (w *directoryWatch) recordRemoval(name string) {
	select {
	case w.removed <- name:
	default:
		w.notificationsLost.Store(true)
	}
}

func (w *directoryWatch) drainRemovals(log func(string)) {
	for range len(w.removed) {
		log(<-w.removed)
	}
}

func (w *directoryWatch) label() string {
	switch {
	case w == nil:
		return "Off"
	case w.changed.Load():
		return localChangesDetected
	case w.failure.Load() != nil:
		return "Unavailable"
	case w.armed.Load():
		return "Watching"
	default:
		return "Starting…"
	}
}

// filtered reports whether the pair's Ignore or Only include lists keep a
// changed path out of the sync. A folder still counts for Only include.
func (w *directoryWatch) filtered(rel string) bool {
	filter := w.filter.Load()
	if filter.Ignored(rel) {
		return true
	}
	if filter.Included(rel) {
		return false
	}
	fi, err := os.Stat(filepath.Join(w.path, filepath.FromSlash(rel)))
	return err == nil && !fi.IsDir()
}
