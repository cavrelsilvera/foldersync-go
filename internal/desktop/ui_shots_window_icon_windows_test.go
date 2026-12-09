//go:build uishots

package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/lxn/walk"
	"github.com/lxn/win"

	"foldersync/internal/core"
)

// Captures the title bar and the taskbar with the window icon.
func TestCaptureWindowIcon(t *testing.T) {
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
	icon, _, err := d.startTray()
	if err != nil {
		t.Fatal(err)
	}
	defer icon.Dispose()
	d.window.Show()
	d.window.SetBounds(walk.Rectangle{X: 40, Y: 40, Width: 1000, Height: 600})
	d.window.Starting().Attach(func() {
		win.SetForegroundWindow(d.window.Handle())
		time.AfterFunc(1200*time.Millisecond, func() {
			d.window.Synchronize(func() {
				var r win.RECT
				win.GetWindowRect(d.window.Handle(), &r)
				r.Right, r.Bottom = r.Left+260, r.Top+40
				if err := captureRect(r, filepath.Join(dir, "title-bar-x4.png"), 4); err != nil {
					t.Error(err)
				}
				win.GetWindowRect(win.FindWindow(syscall.StringToUTF16Ptr("Shell_TrayWnd"), nil), &r)
				if err := captureRect(r, filepath.Join(dir, "taskbar.png"), 1); err != nil {
					t.Error(err)
				}
				d.window.Close()
			})
		})
	})
	d.window.Run()
}
