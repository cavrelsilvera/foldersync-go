package desktop

import (
	"syscall"
	"testing"
	"unsafe"

	"github.com/lxn/win"
)

var procGetTextFace = syscall.NewLazyDLL("gdi32.dll").NewProc("GetTextFaceW")

// The bundled fonts load, and GDI picks them by the names the app uses
// rather than substituting another face.
func TestBundledFontsAreUsed(t *testing.T) {
	if uiFamily != "Inter" {
		t.Fatalf("uiFamily = %q: the bundled font did not load", uiFamily)
	}
	for _, family := range []string{uiFamily, uiSemibold} {
		var lf win.LOGFONT
		lf.LfHeight = -13
		name, _ := syscall.UTF16FromString(family)
		copy(lf.LfFaceName[:], name)
		font := win.CreateFontIndirect(&lf)
		dc := win.CreateCompatibleDC(0)
		old := win.SelectObject(dc, win.HGDIOBJ(font))
		buf := make([]uint16, 64)
		procGetTextFace.Call(uintptr(dc), uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
		win.SelectObject(dc, old)
		win.DeleteDC(dc)
		win.DeleteObject(win.HGDIOBJ(font))
		if got := syscall.UTF16ToString(buf); got != family {
			t.Errorf("GDI used %q for %q", got, family)
		}
	}
}
