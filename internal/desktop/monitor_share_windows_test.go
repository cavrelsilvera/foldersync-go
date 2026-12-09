package desktop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func shareOf(t *testing.T, dir string) string {
	t.Helper()
	abs, _ := filepath.Abs(dir)
	unc := `\\localhost\` + strings.ToUpper(abs[:1]) + `$` + abs[2:]
	if _, err := os.Stat(unc); err != nil {
		t.Skipf("the administrative share is not available: %v", err)
	}
	return unc
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// A network folder gets change notifications and the periodic check.
func TestMonitorWatchesANetworkFolder(t *testing.T) {
	dir := t.TempDir()
	share := shareOf(t, dir)
	if !networkFolder(share) || networkFolder(dir) {
		t.Fatal("networkFolder misjudged the paths")
	}
	w := startDirectoryWatch(share)
	defer func() { w.stop(); <-w.done }()
	waitFor(t, "the watch to start", w.armed.Load)
	os.WriteFile(filepath.Join(dir, "new.txt"), []byte("x"), 0o644)
	waitFor(t, "the change", w.changed.Load)
	if !w.polling.Load() {
		t.Fatal("a network folder must also be checked periodically")
	}
}

// When notifications never come, the periodic check still sees the change.
func TestMonitorChecksANetworkFolderWithoutNotifications(t *testing.T) {
	old := shareCheckInterval
	shareCheckInterval = 200 * time.Millisecond
	defer func() { shareCheckInterval = old }()
	dir := t.TempDir()
	w := &directoryWatch{path: shareOf(t, dir), done: make(chan struct{}), removed: make(chan string, 8)}
	stop := newStopEvent(t)
	go func() { defer close(w.done); w.poll(stop) }()
	defer func() { setStop(stop); <-w.done }()
	waitFor(t, "the first listing", w.armed.Load)
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o644)
	waitFor(t, "the periodic check", w.changed.Load)
	w.changed.Store(false)
	os.WriteFile(filepath.Join(dir, ".fsync-tmp-1"), []byte("x"), 0o644)
	time.Sleep(600 * time.Millisecond)
	if w.changed.Load() {
		t.Fatal("FolderSync's own temp file counted as a change")
	}
}

func newStopEvent(t *testing.T) windows.Handle {
	h, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func setStop(h windows.Handle) { windows.SetEvent(h) }
