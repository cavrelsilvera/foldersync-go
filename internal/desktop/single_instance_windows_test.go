package desktop

import (
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/lxn/win"

	"foldersync/internal/core"
)

// A second launch brings the open window back from the taskbar and from
// the notification area, and ignores windows of other data folders.
func TestSecondLaunchShowsTheOpenWindow(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	dir := t.TempDir()
	app, err := core.Open(dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	defer d.monitor.stop()
	icon, tray, err := d.startTray()
	if err != nil {
		t.Fatal(err)
	}
	defer icon.Dispose()
	defer markInstance(d.window, app.Dir)()
	watchActivation(d.window, func() { d.showFromElsewhere(tray) })
	hwnd := d.window.Handle()
	shown := func() bool { return win.IsWindowVisible(hwnd) && !win.IsIconic(hwnd) }
	steps := []func(){
		func() {
			if ShowRunning(filepath.Join(dir, "other")) {
				t.Error("found a window for another data folder")
			}
			win.ShowWindow(hwnd, win.SW_MINIMIZE) // goes to the notification area
			if shown() {
				t.Error("the window did not hide")
			}
			if !ShowRunning(dir) {
				t.Error("the open window was not found")
			}
		},
		func() {
			if !shown() {
				t.Error("the window stayed in the notification area")
			}
			tray.setVisible(false)
			tray = nil // no notification area: minimize to the taskbar
			win.ShowWindow(hwnd, win.SW_MINIMIZE)
			ShowRunning(dir)
		},
		func() {
			if !shown() {
				t.Error("the window stayed minimized")
			}
		},
	}
	var next func(i int)
	next = func(i int) {
		if i == len(steps) {
			d.window.Close()
			return
		}
		steps[i]()
		time.AfterFunc(400*time.Millisecond, func() { d.window.Synchronize(func() { next(i + 1) }) })
	}
	d.window.Starting().Attach(func() {
		time.AfterFunc(300*time.Millisecond, func() { d.window.Synchronize(func() { next(0) }) })
	})
	d.window.Show()
	d.window.Run()
}
