package desktop

import (
	"runtime"
	"testing"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

var procGetGuiResources = user32.NewProc("GetGuiResources")

func gdiObjects() int {
	n, _, _ := procGetGuiResources.Call(uintptr(windows.CurrentProcess()), 0) // GR_GDIOBJECTS
	return int(n)
}

// A buffered widget that measures text while painting must not leak a GDI
// object per paint. Before releasingMeasure, 300 paints left 300 metafile
// DCs behind; after hours of retry countdowns the pair cards went blank.
func TestBufferedPaintDoesNotLeakGDIObjects(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	mw, err := walk.NewMainWindow()
	if err != nil {
		t.Fatal(err)
	}
	defer mw.Dispose()
	if err := mw.SetLayout(walk.NewVBoxLayout()); err != nil {
		t.Fatal(err)
	}
	font, err := walk.NewFont(uiFamily, 9, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer font.Dispose()
	measured := 0
	cw, err := walk.NewCustomWidgetPixels(mw, 0, releasingMeasure(func(canvas *walk.Canvas, _ walk.Rectangle) error {
		measured = textWidth(canvas, "retrying in 52 s", font)
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	cw.SetPaintMode(walk.PaintBuffered)
	mw.SetBounds(walk.Rectangle{X: 40, Y: 40, Width: 400, Height: 200})
	cw.SetBounds(walk.Rectangle{Width: 300, Height: 100})
	mw.Show()
	paint := func() {
		win.RedrawWindow(cw.Handle(), nil, 0, win.RDW_INVALIDATE|win.RDW_UPDATENOW)
	}
	for range 10 {
		paint()
	}
	before := gdiObjects()
	for range 300 {
		paint()
	}
	after := gdiObjects()
	if measured <= 0 {
		t.Fatalf("text measured %d pixels wide", measured)
	}
	if after-before > 20 {
		t.Fatalf("GDI objects grew from %d to %d over 300 paints", before, after)
	}
}
