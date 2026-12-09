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

// walk lays out a window that comes back from the notification area with
// its minimized size, which shrank it to the minimum. Both a width FolderSync
// fitted to the pairs and a size the user chose must survive the round trip.
func TestWindowKeepsItsSizeWhenItComesBackFromTheTray(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	app, err := core.Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	local := filepath.Join(t.TempDir(), "a long folder name that needs room", "another long folder name", "and one more level of folders")
	if err := os.MkdirAll(local, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := app.SavePair(config.Pair{Name: "long", Local: local, Remote: "/srv/a very long remote folder name that needs room/and another one"}); err != nil {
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
	size := func() (int32, int32) {
		var r win.RECT
		win.GetWindowRect(h, &r)
		return r.Right - r.Left, r.Bottom - r.Top
	}
	var wantW, wantH int32
	check := func(what string) {
		if w, hh := size(); w != wantW || hh != wantH {
			t.Errorf("%s: %dx%d after the tray, want %dx%d", what, w, hh, wantW, wantH)
		}
	}
	steps := []func(){
		func() { d.tick(); d.tick() },
		func() {
			wantW, wantH = size()
			if d.layout.userSized {
				t.Fatal("the fitted width counted as the user's")
			}
			win.ShowWindow(h, win.SW_MINIMIZE)
		},
		func() { tray.restore() },
		func() {
			d.tick()
			check("fitted width")
			if d.layout.userSized {
				t.Error("coming back from the tray counted as a resize by the user")
			}
			var r win.RECT
			win.GetWindowRect(h, &r)
			win.SetWindowPos(h, 0, r.Left, r.Top, r.Right-r.Left+137, r.Bottom-r.Top+41, win.SWP_NOZORDER) // the user resizes
		},
		func() {
			d.tick()
			wantW, wantH = size()
			win.ShowWindow(h, win.SW_MINIMIZE)
		},
		func() { tray.restore() },
		func() {
			d.tick()
			check("the user's size")
			if !d.layout.userSized {
				t.Error("the user's resize was not recorded")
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
	d.ready = true
	d.window.Show()
	d.window.Run()
}
