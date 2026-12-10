package desktop

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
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
			filters[p.ID], _ = config.PairFilter(p.Pair)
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
	polling           atomic.Bool  // a network folder, also checked every shareCheckInterval
	watchLost         atomic.Bool  // the share stopped sending change notifications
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
		if !networkFolder(path) {
			if err := w.listen(stop); err != nil {
				w.setError(err)
			}
			return
		}
		// A share can drop its notifications or never send them, so a
		// periodic check runs beside the watch and takes over if it fails.
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := w.listen(stop); err != nil {
				w.watchLost.Store(true)
			}
		}()
		w.poll(stop)
		wg.Wait()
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
	case w.armed.Load() && w.watchLost.Load():
		return "Checking the network folder every 30 s"
	case w.armed.Load() && w.polling.Load():
		return "Watching the network folder, also checked every 30 s"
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
	if filter.Included(rel) && !filter.TopOnly() {
		return false
	}
	fi, err := os.Stat(filepath.Join(w.path, filepath.FromSlash(rel)))
	if filter.TopOnly() {
		return err == nil && fi.IsDir() || err == nil && !filter.Included(rel)
	}
	return err == nil && !fi.IsDir()
}

// shareCheckInterval is how often a network folder is compared with its
// last listing, in case the share sends no change notifications.
var shareCheckInterval = 30 * time.Second

// networkFolder reports whether path is on a share: \server\share,
// \?\UNC\..., or a mapped network drive.
func networkFolder(path string) bool {
	volume := filepath.VolumeName(path)
	upper := strings.ToUpper(volume)
	if strings.HasPrefix(upper, `\\?\UNC\`) || strings.HasPrefix(volume, `\\`) && !strings.HasPrefix(volume, `\\?\`) && !strings.HasPrefix(volume, `\\.\`) {
		return true
	}
	root, err := windows.UTF16PtrFromString(volume + `\`)
	return err == nil && windows.GetDriveType(root) == windows.DRIVE_REMOTE
}

// poll compares the folder with its last listing until stop is set. A
// difference counts as a change; an unreachable share shows as unavailable
// until it answers again.
func (w *directoryWatch) poll(stop windows.Handle) {
	w.polling.Store(true)
	last, err := w.listing()
	for {
		if err != nil {
			w.setError(fmt.Errorf("the network folder is not reachable (%w)", err))
		} else {
			w.failure.Store(nil)
			w.armed.Store(true)
		}
		if event, _ := windows.WaitForSingleObject(stop, uint32(shareCheckInterval/time.Millisecond)); event != uint32(windows.WAIT_TIMEOUT) {
			return
		}
		next, nextErr := w.listing()
		if nextErr == nil && err == nil && next != last {
			w.markChanged()
		}
		if nextErr == nil {
			last = next
		}
		err = nextErr
	}
}

// listing fingerprints the names, sizes and dates under the folder that
// take part in a sync.
func (w *directoryWatch) listing() (uint64, error) {
	h := fnv.New64a()
	var walk func(dir, rel string) error
	walk = func(dir, rel string) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			crel := name
			if rel != "" {
				crel = rel + "/" + name
			}
			if core.IsIgnoredSyncName(name) || w.filter.Load().Ignored(crel) || entry.IsDir() && w.filter.Load().TopOnly() {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				continue // removed while listing
			}
			fmt.Fprintf(h, "%s\x00%d\x00%d\x00%t\n", crel, info.Size(), info.ModTime().UnixNano(), entry.IsDir())
			if entry.IsDir() && entry.Type()&os.ModeSymlink == 0 {
				if err := walk(filepath.Join(dir, name), crel); err != nil {
					return err
				}
			}
		}
		return nil
	}
	err := walk(w.path, "")
	return h.Sum64(), err
}
