package desktop

import (
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

var (
	procFillRect         = windows.NewLazySystemDLL("user32.dll").NewProc("FillRect")
	procCreateSolidBrush = windows.NewLazySystemDLL("gdi32.dll").NewProc("CreateSolidBrush")
)

// Fills of the primary button: normal, pressed, disabled.
var (
	primaryFill    = walk.RGB(0x3B, 0x5B, 0x8C)
	primaryPressed = walk.RGB(0x2E, 0x48, 0x70)
	primaryOff     = walk.RGB(0xA9, 0xB6, 0xCA)
)

// primaryButton paints a push button as the dialog's main action: filled
// blue, white text, square corners. Keyboard, focus and accessibility stay
// the standard button's.
func primaryButton(button *walk.PushButton) {
	hwnd := button.Handle()
	primaryButtons[hwnd] = true
	var previous uintptr
	proc := windows.NewCallback(func(h win.HWND, msg uint32, wParam, lParam uintptr) uintptr {
		switch msg {
		case win.WM_ERASEBKGND:
			return 1
		case win.WM_PAINT:
			paintPrimary(h)
			return 0
		}
		return win.CallWindowProc(previous, h, msg, wParam, lParam)
	})
	previous = win.SetWindowLongPtr(hwnd, win.GWLP_WNDPROC, proc)
	win.InvalidateRect(hwnd, nil, true)
}

func paintPrimary(h win.HWND) {
	var ps win.PAINTSTRUCT
	dc := win.BeginPaint(h, &ps)
	defer win.EndPaint(h, &ps)
	var rect win.RECT
	win.GetClientRect(h, &rect)
	fill := primaryFill
	state := win.SendMessage(h, win.BM_GETSTATE, 0, 0)
	switch {
	case !win.IsWindowEnabled(h):
		fill = primaryOff
	case state&win.BST_PUSHED != 0:
		fill = primaryPressed
	}
	brush, _, _ := procCreateSolidBrush.Call(uintptr(fill))
	procFillRect.Call(uintptr(dc), uintptr(unsafe.Pointer(&rect)), brush)
	win.DeleteObject(win.HGDIOBJ(brush))
	font := win.HGDIOBJ(win.SendMessage(h, win.WM_GETFONT, 0, 0))
	old := win.SelectObject(dc, font)
	win.SetBkMode(dc, win.TRANSPARENT)
	win.SetTextColor(dc, win.COLORREF(walk.RGB(0xFF, 0xFF, 0xFF)))
	text := make([]uint16, 128)
	length := int32(win.SendMessage(h, win.WM_GETTEXT, uintptr(len(text)), uintptr(unsafe.Pointer(&text[0]))))
	win.DrawTextEx(dc, &text[0], length, &rect, win.DT_CENTER|win.DT_VCENTER|win.DT_SINGLELINE|win.DT_HIDEPREFIX, nil)
	win.SelectObject(dc, old)
	if win.GetFocus() == h {
		inset := rect
		inset.Left, inset.Top, inset.Right, inset.Bottom = inset.Left+3, inset.Top+3, inset.Right-3, inset.Bottom-3
		win.SetTextColor(dc, win.COLORREF(walk.RGB(0xFF, 0xFF, 0xFF)))
		win.DrawFocusRect(dc, &inset)
	}
}
