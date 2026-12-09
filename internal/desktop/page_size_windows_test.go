package desktop

import (
	"runtime"
	"testing"
	"time"

	"github.com/lxn/walk"
	"github.com/lxn/win"

	"foldersync/internal/core"
)

// Switching pages or the connection protocol must not move or resize the window.
func TestPageSwitchKeepsWindowBounds(t *testing.T) {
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

	sizes := []walk.Rectangle{
		{X: 40, Y: 40, Width: 1280, Height: 800},
		{X: 40, Y: 40, Width: minimumWindowWidth, Height: minimumWindowHeight},
	}
	type step struct {
		name string
		run  func()
	}
	protocol := func(sftp bool) func() {
		return func() {
			d.tabs.SetCurrentIndex(connectionsTab)
			d.sftpChoice.SetChecked(sftp)
			d.webdavChoice.SetChecked(!sftp)
			d.showProtocol(sftp)
		}
	}
	page := func(i int) func() { return func() { d.tabs.SetCurrentIndex(i) } }
	steps := []step{
		{"transfers", page(transfersTab)}, {"connections", page(connectionsTab)}, {"sftp form", protocol(true)},
		{"webdav form", protocol(false)}, {"activity", page(activityTab)}, {"settings", page(settingsTab)},
		{"folder pairs", page(folderPairsTab)},
	}
	var want walk.Rectangle
	sizeIndex, stepIndex := 0, -2
	var tick func()
	tick = func() {
		if stepIndex >= 0 {
			if got := d.window.BoundsPixels(); got != want {
				t.Errorf("size %d: showing %s changed the window from %v to %v", sizeIndex, steps[stepIndex].name, want, got)
			}
		}
		stepIndex++
		if stepIndex == len(steps) {
			sizeIndex, stepIndex = sizeIndex+1, -1
		}
		if sizeIndex == len(sizes) {
			d.tabs.SetCurrentIndex(connectionsTab)
			win.ShowWindow(d.window.Handle(), win.SW_MAXIMIZE)
			d.tabs.SetCurrentIndex(folderPairsTab)
			d.tabs.SetCurrentIndex(connectionsTab)
			if !win.IsZoomed(d.window.Handle()) {
				t.Error("a maximized window left the maximized state after a page switch")
			}
			d.window.Close()
			return
		}
		if stepIndex < 0 {
			d.tabs.SetCurrentIndex(folderPairsTab)
			d.window.SetBoundsPixels(walk.Rectangle{X: sizes[sizeIndex].X, Y: sizes[sizeIndex].Y,
				Width: d.window.IntFrom96DPI(sizes[sizeIndex].Width), Height: d.window.IntFrom96DPI(sizes[sizeIndex].Height)})
		} else {
			steps[stepIndex].run()
		}
		time.AfterFunc(150*time.Millisecond, func() {
			d.window.Synchronize(func() {
				if stepIndex < 0 {
					want = d.window.BoundsPixels()
					checkPairsFill(t, d, sizeIndex)
				}
				tick()
			})
		})
	}
	d.window.Starting().Attach(func() { time.AfterFunc(300*time.Millisecond, func() { d.window.Synchronize(tick) }) })
	d.window.Run()
}

// checkPairsFill asserts the card list takes the spare height: room for six
// table rows at least, reaching the page bottom.
func checkPairsFill(t *testing.T, d *desktop, size int) {
	t.Helper()
	scroll := d.cards.scroll
	if min := scroll.IntFrom96DPI(tableFloor(tableRowHeight)); scroll.HeightPixels() < min {
		t.Errorf("size %d: pair list is %d px tall, want at least %d", size, scroll.HeightPixels(), min)
	}
	page := d.tabs.pages[folderPairsTab]
	gap := page.ClientBoundsPixels().Height - (scroll.BoundsPixels().Y + scroll.HeightPixels())
	if limit := scroll.IntFrom96DPI(pageMargins.Bottom + 8); gap > limit {
		t.Errorf("size %d: %d px of empty space under the pair list, want at most %d", size, gap, limit)
	}
}
