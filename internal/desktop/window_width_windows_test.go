package desktop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/lxn/walk"
	"github.com/lxn/win"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

func TestAutoWindowWidthFitsContentWithinLimits(t *testing.T) {
	for _, c := range []struct {
		name                           string
		content, chrome, minimum, work int
		want                           int
	}{
		{"fits the content", 1100, 400, 1200, 2560, 1500},
		{"capped at 65% of the work area", 2000, 400, 1200, 2560, 1664},
		{"never below the minimum", 500, 400, 1200, 2560, 1200},
		{"minimum wins on a small screen", 2000, 400, 1200, 1366, 1200},
	} {
		if got := autoWindowWidth(c.content, c.chrome, c.minimum, c.work); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}

func TestClampToWorkBringsWindowsBackOnScreen(t *testing.T) {
	work := win.RECT{Left: 0, Top: 0, Right: 1920, Bottom: 1040}
	for _, c := range []struct {
		name     string
		in, want win.RECT
	}{
		{"inside stays", win.RECT{Left: 100, Top: 50, Right: 1300, Bottom: 780}, win.RECT{Left: 100, Top: 50, Right: 1300, Bottom: 780}},
		{"disconnected monitor on the left", win.RECT{Left: -2500, Top: 200, Right: -1300, Bottom: 930}, win.RECT{Left: 0, Top: 200, Right: 1200, Bottom: 930}},
		{"past the right and bottom", win.RECT{Left: 1800, Top: 900, Right: 3000, Bottom: 1630}, win.RECT{Left: 720, Top: 310, Right: 1920, Bottom: 1040}},
		{"larger than the work area", win.RECT{Left: -10, Top: -10, Right: 3000, Bottom: 2000}, work},
	} {
		if got := clampToWork(c.in, work); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func longPathApp(t *testing.T, layout *windowLayout) *core.App {
	t.Helper()
	dir := t.TempDir()
	if layout != nil {
		data, _ := json.Marshal(layout)
		if err := os.WriteFile(filepath.Join(dir, windowLayoutFilename), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	app, err := core.Open(dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	password := "pass"
	if _, err := app.SaveWebDAV(core.ServerInput{Name: "nas", URL: "https://127.0.0.1:5006", Username: "user", Password: &password}); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(t.TempDir(), "A folder with a fairly long name", "and another long nested folder name")
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	remote := "/follow-me/AI-Chrome/" + strings.Repeat("deeply-nested-remote-folder/", 3)
	if _, err := app.SavePair(config.Pair{Name: "Long paths", Local: local, Remote: remote}); err != nil {
		t.Fatal(err)
	}
	return app
}

func TestWindowWidensToShowLongPaths(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	d, err := createDesktop(longPathApp(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	r, face, need := runUntilFitted(t, d)
	info, ok := monitorNear(r)
	if !ok {
		t.Fatal("no monitor")
	}
	limit := int(info.RcWork.Right-info.RcWork.Left) * autoWidthPercent / 100
	width := int(r.Right - r.Left)
	minimum := walk.IntFrom96DPI(minimumWindowWidth, d.window.DPI())
	if width <= minimum && limit > minimum {
		t.Fatalf("the window kept the minimum width %d although the paths need more", width)
	}
	if width > max(limit, minimum) {
		t.Fatalf("width %d is over 65%% of the work area (%d)", width, limit)
	}
	t.Logf("window %d px, card face %d of %d needed, cap %d", width, face, need, limit)
	if width < limit && face < need {
		t.Fatal("the window stopped below the cap but the card still shortens its text")
	}
}

func TestSavedSizeWinsOverAutomaticWidth(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	saved := &windowLayout{X: 60, Y: 60, Width: minimumWindowWidth + 10, Height: minimumWindowHeight, UserSized: true}
	d, err := createDesktop(longPathApp(t, saved))
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	r := normalBounds(t, d.window)
	if got := walk.IntTo96DPI(int(r.Right-r.Left), d.window.DPI()); got > saved.Width+1 {
		t.Fatalf("the window grew to %d over the user's width %d", got, saved.Width)
	}

	d.window.Show()
	d.tick()
	win.SetWindowPos(d.window.Handle(), 0, 60, 60, int32(walk.IntFrom96DPI(1300, d.window.DPI())), int32(walk.IntFrom96DPI(800, d.window.DPI())), win.SWP_NOZORDER)
	d.saveLayoutIfChanged()
	data, err := os.ReadFile(filepath.Join(d.app.Dir, windowLayoutFilename))
	if err != nil {
		t.Fatal(err)
	}
	var stored windowLayout
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatal(err)
	}
	if !stored.UserSized || stored.Width < 1298 || stored.Width > 1302 {
		t.Fatalf("a resize was not saved as the user's size: %+v", stored)
	}
}

func TestResizeByUserIsRemembered(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	d, err := createDesktop(longPathApp(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	d.window.Show()
	d.tick()
	if d.layout.userSized {
		t.Fatal("the automatic width counted as the user's size")
	}
	win.ShowWindow(d.window.Handle(), win.SW_MAXIMIZE)
	if !d.layout.userSized || !d.layout.dirty {
		t.Fatal("maximizing was not recorded as the user's choice")
	}
}

func TestOffScreenLayoutIsRestoredOnAMonitor(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	saved := &windowLayout{X: -30000, Y: -30000, Width: minimumWindowWidth, Height: minimumWindowHeight, UserSized: true}
	d, err := createDesktop(longPathApp(t, saved))
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	r := normalBounds(t, d.window)
	info, ok := monitorNear(r)
	if !ok {
		t.Fatal("no monitor")
	}
	if r.Left < info.RcMonitor.Left || r.Top < info.RcMonitor.Top || r.Right > info.RcMonitor.Right || r.Bottom > info.RcMonitor.Bottom {
		t.Fatalf("the restored window %+v is not on the monitor %+v", r, info.RcMonitor)
	}
}

// runUntilFitted runs the window's message loop, as FolderSync does, until
// the startup width fit has run, and reads the result before closing.
func runUntilFitted(t *testing.T, d *desktop) (bounds win.RECT, face, need int) {
	t.Helper()
	d.window.Show()
	deadline := time.Now().Add(10 * time.Second)
	var check func()
	check = func() {
		if d.layout.fitted || time.Now().After(deadline) {
			bounds = normalBounds(t, d.window)
			face, need = d.cards.cards[0].face.BoundsPixels().Width, d.cards.neededFaceWidth()
			d.window.Close()
			return
		}
		time.AfterFunc(50*time.Millisecond, func() { d.window.Synchronize(check) })
	}
	d.window.Starting().Attach(func() { time.AfterFunc(50*time.Millisecond, func() { d.window.Synchronize(check) }) })
	d.window.Run()
	if !d.layout.fitted {
		t.Fatal("the startup width fit never ran")
	}
	return bounds, face, need
}
