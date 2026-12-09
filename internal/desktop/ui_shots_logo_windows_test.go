//go:build uishots

package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/lxn/walk"
	"github.com/lxn/win"

	"foldersync/internal/core"
)

// Captures the rail header with the logo, at window size and enlarged.
func TestCaptureLogo(t *testing.T) {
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
	d.window.Show()
	d.window.SetBounds(walk.Rectangle{X: 40, Y: 40, Width: 1000, Height: 600})
	d.window.Starting().Attach(func() {
		win.SetWindowPos(d.window.Handle(), win.HWND_TOPMOST, 0, 0, 0, 0, win.SWP_NOMOVE|win.SWP_NOSIZE)
		win.SetForegroundWindow(d.window.Handle())
		time.AfterFunc(900*time.Millisecond, func() {
			d.window.Synchronize(func() {
				if err := captureWindow(d.window.Handle(), filepath.Join(dir, "window.png")); err != nil {
					t.Error(err)
				}
				var r win.RECT
				win.GetWindowRect(d.tabs.control.Handle(), &r)
				dpi := d.tabs.control.DPI()
				r.Right, r.Bottom = r.Left+int32(scalePixels(railWidth, dpi)), r.Top+int32(scalePixels(railTop, dpi))
				if err := captureRect(r, filepath.Join(dir, "rail-header.png"), 1); err != nil {
					t.Error(err)
				}
				if err := captureRect(r, filepath.Join(dir, "rail-header-x4.png"), 4); err != nil {
					t.Error(err)
				}
				d.window.Close()
			})
		})
	})
	d.window.Run()
}
