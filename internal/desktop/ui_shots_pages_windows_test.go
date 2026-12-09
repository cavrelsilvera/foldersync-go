//go:build uishots

package desktop

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/lxn/walk"
	"github.com/lxn/win"

	"foldersync/internal/core"
)

// Captures every page after switching to it from the rail.
func TestCapturePageSwitch(t *testing.T) {
	dir := os.Getenv("FSYNC_SHOTS")
	if dir == "" {
		t.Skip("FSYNC_SHOTS is not set")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	app, err := core.Open(t.TempDir(), time.Second)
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
	d.window.Show()
	d.window.SetBounds(walk.Rectangle{X: 40, Y: 40, Width: 1280, Height: 720})
	order := []int{connectionsTab, activityTab, 4, connectionsTab, 0}
	var next func(i int)
	next = func(i int) {
		if i == len(order) {
			d.window.Close()
			return
		}
		d.tabs.SetCurrentIndex(order[i])
		time.AfterFunc(500*time.Millisecond, func() {
			d.window.Synchronize(func() {
				if err := captureWindow(d.window.Handle(), filepath.Join(dir, fmt.Sprintf("page-%d-%d.png", i, order[i]))); err != nil {
					t.Error(err)
				}
				next(i + 1)
			})
		})
	}
	d.window.Starting().Attach(func() {
		win.SetWindowPos(d.window.Handle(), win.HWND_TOPMOST, 0, 0, 0, 0, win.SWP_NOMOVE|win.SWP_NOSIZE)
		d.ready = true
		time.AfterFunc(500*time.Millisecond, func() { d.window.Synchronize(func() { next(0) }) })
	})
	d.window.Run()
}
