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

	"foldersync/internal/config"
	"foldersync/internal/core"
)

// Captures a pair card during a sync, with its percentage and time left,
// beside an inactive card.
func TestCaptureTimeLeft(t *testing.T) {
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
	for _, p := range []config.Pair{
		{Name: "follow-me", Remote: "/follow-me/AI-Chrome/backups", AutoSync: true, MonitorLocal: true},
		{Name: "archive", Remote: "/archive/2026", Disabled: true},
	} {
		p.Local = filepath.Join(t.TempDir(), p.Name)
		if err := os.MkdirAll(p.Local, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := app.SavePair(p); err != nil {
			t.Fatal(err)
		}
	}
	var done int64 = 600 << 20
	runProgress = func(_ *core.App, id string) (int64, int64, bool) {
		done += 2 << 20
		return min(done, 1000<<20), 1000 << 20, true
	}
	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	defer d.monitor.stop()
	d.window.Show()
	d.window.SetBounds(walk.Rectangle{X: 40, Y: 40, Width: 1280, Height: 520})
	syncing := func() {
		for i := range d.pairs {
			if d.pairs[i].Name == "follow-me" {
				d.pairs[i].Status.Running, d.pairs[i].Status.Automatic = true, true
				d.model.rows[i].cells[pairStatusColumn] = "Auto-syncing"
			}
		}
		d.updateSelection()
	}
	steps := []func(){
		func() { d.tabs.SetCurrentIndex(0); d.ready = true; d.refresh(); syncing() },
		syncing, syncing, syncing,
		func() {
			syncing()
			if err := captureWindow(d.window.Handle(), filepath.Join(dir, "card-time-left.png")); err != nil {
				t.Error(err)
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
		time.AfterFunc(600*time.Millisecond, func() { d.window.Synchronize(func() { next(i + 1) }) })
	}
	d.window.Starting().Attach(func() {
		win.SetWindowPos(d.window.Handle(), win.HWND_TOPMOST, 0, 0, 0, 0, win.SWP_NOMOVE|win.SWP_NOSIZE)
		win.SetForegroundWindow(d.window.Handle())
		time.AfterFunc(500*time.Millisecond, func() { d.window.Synchronize(func() { next(0) }) })
	})
	d.window.Run()
}
