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

// Captures the Activity log with 12-hour times.
func TestCaptureActivityClock(t *testing.T) {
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
	app.Log("follow-me", "info", "uploading DOC_PRT.7z.001 (12884901888 bytes)")
	app.Log("follow-me", "info", "uploaded DOC_PRT.7z.001")
	app.Log("follow-me", "info", "sync finished: 1 up, 0 down, 0 deleted, 0 conflicts, 0 errors")
	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	d.window.Show()
	d.window.SetBounds(walk.Rectangle{X: 40, Y: 40, Width: 1280, Height: 700})
	d.window.Starting().Attach(func() {
		win.SetWindowPos(d.window.Handle(), win.HWND_TOPMOST, 0, 0, 0, 0, win.SWP_NOMOVE|win.SWP_NOSIZE)
		win.SetForegroundWindow(d.window.Handle())
		time.AfterFunc(500*time.Millisecond, func() {
			d.window.Synchronize(func() {
				d.tabs.SetCurrentIndex(activityTab)
				d.activity.refresh(true)
				time.AfterFunc(700*time.Millisecond, func() {
					d.window.Synchronize(func() {
						if err := captureWindow(d.window.Handle(), filepath.Join(dir, "activity-12-hour.png")); err != nil {
							t.Error(err)
						}
						d.window.Close()
					})
				})
			})
		})
	})
	d.window.Run()
}
