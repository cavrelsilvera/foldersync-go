//go:build uishots

package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/lxn/win"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

// Captures the window after it comes back from the notification area, first
// at the width fitted to the pairs, then at a size the user chose.
func TestCaptureRestoreFromTray(t *testing.T) {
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
	local := filepath.Join(t.TempDir(), "Chrome backups for the follow-me pair", "archives of DOC_PRT parts", "2026 December", "weekly full and incremental sets")
	if err := os.MkdirAll(local, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := app.SavePair(config.Pair{Name: "follow-me", Local: local, Remote: "/follow-me/AI-Chrome/backups/archives of DOC_PRT parts/2026 December/weekly full and incremental sets"}); err != nil {
		t.Fatal(err)
	}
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
	tray.restoring = d.returnFromTray
	h := d.window.Handle()
	shot := func(name string) {
		if err := captureWindow(h, filepath.Join(dir, name+".png")); err != nil {
			t.Error(err)
		}
	}
	steps := []func(){
		func() { d.tabs.SetCurrentIndex(0); d.refresh() },
		func() { d.tick() },
		func() { win.ShowWindow(h, win.SW_MINIMIZE) },
		func() { tray.restore() },
		func() { d.tick(); shot("1-auto-width-after-tray") },
		func() {
			var r win.RECT
			win.GetWindowRect(h, &r)
			win.SetWindowPos(h, 0, r.Left, r.Top, r.Right-r.Left+160, r.Bottom-r.Top+60, win.SWP_NOZORDER)
		},
		func() { d.tick(); win.ShowWindow(h, win.SW_MINIMIZE) },
		func() { tray.restore() },
		func() { d.tick(); shot("2-your-size-after-tray") },
	}
	var next func(i int)
	next = func(i int) {
		if i == len(steps) {
			d.window.Close()
			return
		}
		steps[i]()
		time.AfterFunc(600*time.Millisecond, func() { d.window.Synchronize(func() { next(i + 1) }) })
	}
	d.window.Starting().Attach(func() {
		win.SetWindowPos(h, win.HWND_TOPMOST, 0, 0, 0, 0, win.SWP_NOMOVE|win.SWP_NOSIZE)
		time.AfterFunc(500*time.Millisecond, func() { d.window.Synchronize(func() { next(0) }) })
	})
	d.ready = true
	d.window.Show()
	d.window.Run()
}
