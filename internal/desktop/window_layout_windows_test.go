package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

func TestPairCardShowsFolderChipAndStatus(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	app, err := core.Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	password := "test password"
	if err = app.SetServer(core.ServerInput{URL: "https://nas.example.test:5006", Username: "sync", Password: &password}); err != nil {
		t.Fatal(err)
	}
	pair, err := app.SavePair(config.Pair{Local: t.TempDir(), Remote: "/example", AutoSync: true, CheckSeconds: 90})
	if err != nil {
		t.Fatal(err)
	}
	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	d.window.Show()
	d.window.SetBounds(walk.Rectangle{X: 40, Y: 40, Width: 1280, Height: 800})
	d.window.Starting().Attach(func() {
		time.AfterFunc(150*time.Millisecond, func() {
			d.window.Synchronize(func() {
				defer d.window.Close()
				if len(d.cards.cards) != 1 {
					t.Errorf("want one card, got %d", len(d.cards.cards))
					return
				}
				card := d.cards.cards[0]
				if card.shown.local != pair.Local {
					t.Errorf("local chip shows %q, want %q", card.shown.local, pair.Local)
				}
				if !strings.Contains(card.shown.detail, "every 90 s") {
					t.Errorf("the card should show the pair's check interval: %q", card.shown.detail)
				}
				if min := card.face.IntFrom96DPI(cardFaceHeight); card.face.HeightPixels() < min || card.face.WidthPixels() < card.face.IntFrom96DPI(300) {
					t.Errorf("card text area is clipped to %v (frame %v body %v scroll %v)", card.face.BoundsPixels(), card.frame.BoundsPixels(), card.body.BoundsPixels(), d.cards.scroll.BoundsPixels())
				}
				card.face.Invalidate()
				win.UpdateWindow(card.face.Handle())
				chip := card.localChip
				if !card.onLocalChip(chip.X+chip.Width/2, chip.Y+chip.Height/2) {
					t.Errorf("the middle of the local chip %v is not a folder link (face client %v)", chip, card.face.ClientBoundsPixels())
				}
				if card.onLocalChip(chip.X+chip.Width+2, chip.Y+chip.Height/2) || card.onLocalChip(chip.X+1, chip.Y+chip.Height+4) {
					t.Error("space beside or under the local chip opened the folder")
				}
				visible := 0
				for _, button := range []*walk.PushButton{card.sync, card.edit, card.more, card.drop} {
					if button.Visible() {
						visible++
					}
				}
				if visible > cardButtons {
					t.Errorf("a card shows %d buttons, want at most %d", visible, cardButtons)
				}
			})
		})
	})
	d.window.Run()
}

func TestWindowRestoresBoundsAndIgnoresOldColumnWidths(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	app, err := core.Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	before, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer before.window.Dispose()
	if before.window.Title() != "FolderSync "+core.Version {
		t.Fatalf("title is missing the app version: %q", before.window.Title())
	}
	minimum := walk.SizeFrom96DPI(walk.Size{Width: 1200, Height: 730}, before.window.DPI())
	if got := before.window.MinSizePixels(); got != minimum {
		t.Fatalf("minimum size = %+v, want %+v", got, minimum)
	}

	before.window.Show()
	if err := before.window.SetBounds(walk.Rectangle{X: 51, Y: 43, Width: 1250, Height: 760}); err != nil {
		t.Fatal(err)
	}
	want := normalBounds(t, before.window)
	if err := before.window.Close(); err != nil {
		t.Fatal(err)
	}
	// A layout saved by the table version still restores.
	file := filepath.Join(app.Dir, windowLayoutFilename)
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), "{", `{"columns": {"name": 161, "local": 240},`, 1))
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}

	after, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer after.window.Dispose()
	after.window.Show()
	if got := normalBounds(t, after.window); got != want {
		t.Fatalf("restored position or size differs: got %+v, want %+v", got, want)
	}
}

func normalBounds(t *testing.T, window *walk.MainWindow) win.RECT {
	t.Helper()
	var placement win.WINDOWPLACEMENT
	placement.Length = uint32(unsafe.Sizeof(placement))
	if !win.GetWindowPlacement(window.Handle(), &placement) {
		t.Fatal("could not read window placement")
	}
	return placement.RcNormalPosition
}

func TestPairDialogOpensOnOwnerMonitor(t *testing.T) {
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

	editor := pairEditor{owner: d}
	if err := editor.create(); err != nil {
		t.Fatal(err)
	}
	defer editor.dialog.Dispose()
	ownerMonitor := win.MonitorFromWindow(d.window.Handle(), win.MONITOR_DEFAULTTONEAREST)
	info := win.MONITORINFO{}
	info.CbSize = uint32(unsafe.Sizeof(info))
	if !win.GetMonitorInfo(ownerMonitor, &info) {
		t.Fatal("could not read the owner's monitor")
	}
	// Simulate a hidden dialog initially positioned by Windows away from its owner.
	if !win.SetWindowPos(editor.dialog.Handle(), 0, info.RcWork.Right+500, info.RcWork.Bottom+500,
		0, 0, win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_NOACTIVATE) {
		t.Fatal("could not move the hidden dialog")
	}
	placeDialogOnOwnerMonitor(editor.dialog, d.window)
	if editor.dialog.Visible() || win.MonitorFromWindow(editor.dialog.Handle(), win.MONITOR_DEFAULTTONULL) != ownerMonitor {
		t.Fatal("the hidden dialog should already be on the owner's monitor")
	}
	editor.dialog.Show()
	if win.MonitorFromWindow(editor.dialog.Handle(), win.MONITOR_DEFAULTTONULL) != ownerMonitor {
		t.Fatal("the opened dialog moved off the owner's monitor")
	}

	browser := remoteBrowser{app: app}
	if err := browser.create(editor.dialog, "/"); err != nil {
		t.Fatal(err)
	}
	defer browser.dialog.Dispose()
	if browser.dialog.Visible() || win.MonitorFromWindow(browser.dialog.Handle(), win.MONITOR_DEFAULTTONULL) != ownerMonitor {
		t.Fatal("the hidden NAS browser should already be on the editor's monitor")
	}
	browser.dialog.Show()
	if win.MonitorFromWindow(browser.dialog.Handle(), win.MONITOR_DEFAULTTONULL) != ownerMonitor {
		t.Fatal("the opened NAS browser moved off the editor's monitor")
	}
}

func TestTransferLayoutKeepsStatusAndDetailsCloseOnResize(t *testing.T) {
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
	if err := d.tabs.SetCurrentIndex(transfersTab); err != nil {
		t.Fatal(err)
	}
	p := &d.transfers
	p.views = []core.TransferView{{ID: 1, File: "archive.zip", Size: 100, Bytes: 50, Upload: true}}
	p.render(time.Now(), nil)
	check := func() {
		gap := func(above, below walk.Widget) int {
			var a, b win.RECT
			if !win.GetWindowRect(above.Handle(), &a) || !win.GetWindowRect(below.Handle(), &b) {
				t.Error("could not read transfer control geometry")
			}
			return int(b.Top - a.Bottom)
		}
		limit := walk.SizeFrom96DPI(walk.Size{Height: 38}, d.window.DPI()).Height
		for _, pair := range [][2]walk.Widget{
			{p.summary, p.caption}, {p.caption, p.overview.control},
			{p.overview.control, p.table}, {p.table, p.details},
		} {
			if actual := gap(pair[0], pair[1]); actual < 0 || actual > limit {
				t.Errorf("gap between %T and %T is %d pixels, want 0–%d", pair[0], pair[1], actual, limit)
			}
		}
	}
	d.window.Starting().Attach(func() {
		time.AfterFunc(100*time.Millisecond, func() {
			d.window.Synchronize(func() {
				check()
				if err := d.window.SetSize(walk.Size{Width: 1320, Height: 940}); err != nil {
					t.Error(err)
				}
				time.AfterFunc(100*time.Millisecond, func() {
					d.window.Synchronize(func() {
						check()
						d.window.Close()
					})
				})
			})
		})
	})
	d.window.Run()
}
