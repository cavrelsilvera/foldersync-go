package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/lxn/win"

	"foldersync/internal/core"
)

func closeTestDesktop(t *testing.T, dir string) *desktop {
	t.Helper()
	app, err := core.Open(dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close() })
	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	d.watchClose()
	d.window.Show()
	return d
}

func sendClose(d *desktop) {
	win.SendMessage(d.window.Handle(), win.WM_SYSCOMMAND, win.SC_CLOSE, 0)
}

func TestCloseButtonFollowsTheSetting(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	dir := t.TempDir()
	d := closeTestDesktop(t, dir)
	defer d.monitor.stop()

	// Minimize: the window stays and the app keeps running. Without a
	// notification area it minimizes to the taskbar.
	d.closeChoice.SetCurrentIndex(1)
	if d.closeAction != closeMinimize {
		t.Fatalf("setting = %q", d.closeAction)
	}
	sendClose(d)
	if d.window.IsDisposed() || !win.IsIconic(d.window.Handle()) {
		t.Fatal("the close button exited instead of minimizing")
	}
	data, err := os.ReadFile(filepath.Join(dir, windowLayoutFilename))
	if err != nil || !strings.Contains(string(data), `"closeAction": "minimize"`) {
		t.Fatalf("setting not saved: %s %v", data, err)
	}

	// A close that is not the user's (the tray's Quit) exits even set to minimize.
	win.ShowWindow(d.window.Handle(), win.SW_RESTORE)
	d.window.Close()
	if !d.window.IsDisposed() {
		t.Fatal("Quit did not exit")
	}

	// The setting is read back at the next start.
	d.monitor.stop()
	d.app.Close()
	d2 := closeTestDesktop(t, dir)
	defer d2.monitor.stop()
	if d2.closeAction != closeMinimize || d2.closeChoice.CurrentIndex() != 1 {
		t.Fatalf("reloaded %q, index %d", d2.closeAction, d2.closeChoice.CurrentIndex())
	}
	d2.closeChoice.SetCurrentIndex(2)
	sendClose(d2)
	if !d2.window.IsDisposed() {
		t.Fatal("Exit did not close the window")
	}
}

// Windows shutting down or signing out never waits on the question.
func TestCloseDuringSignOutExitsWithoutAsking(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	d := closeTestDesktop(t, t.TempDir())
	defer d.monitor.stop()
	win.SendMessage(d.window.Handle(), wmQueryEndSession, 0, 0)
	sendClose(d)
	if !d.window.IsDisposed() {
		t.Fatal("sign-out close did not exit")
	}
}
