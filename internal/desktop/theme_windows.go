package desktop

import (
	"syscall"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"foldersync/internal/config"
)

// darkTheme is set once at startup, before any window is built: the palette
// is read when windows are declared, so a change applies on the next start.
// High contrast wins over it.
var darkTheme bool

// useTheme picks the palette for theme ("" light, dark or system).
func useTheme(theme string) {
	darkTheme = theme == config.ThemeDark || theme == config.ThemeSystem && windowsAppsDark()
	base100 = 0 // makes loadTheme reload
	loadTheme()
}

// windowsAppsDark reads the "Choose your app mode" setting of Windows.
func windowsAppsDark() bool {
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer key.Close()
	light, _, err := key.GetIntegerValue("AppsUseLightTheme")
	return err == nil && light == 0
}

// darkenLocalColors swaps the colors the tree, the pair editor and the primary
// button keep outside the palette.
func darkenLocalColors() {
	treeBlue, excludedTint, excludedInk = walk.RGB(0x7F, 0xA6, 0xE6), walk.RGB(0x3A, 0x24, 0x2A), walk.RGB(0xF2, 0x8F, 0xA3)
	disabledFill, boxBorder, disabledLines = walk.RGB(0x2A, 0x2F, 0x38), walk.RGB(0x7A, 0x85, 0x96), walk.RGB(0x3E, 0x45, 0x50)
	stripFill, stripLine, boxLine = walk.RGB(0x22, 0x27, 0x2F), walk.RGB(0x35, 0x3C, 0x47), walk.RGB(0x3E, 0x46, 0x52)
	panelFill, syncedTint, syncedInk = walk.RGB(0x22, 0x27, 0x2F), walk.RGB(0x1E, 0x35, 0x2A), walk.RGB(0x5F, 0xD3, 0x9A)
	leftOutTint = walk.RGB(0x3A, 0x24, 0x2A)
	primaryFill, primaryPressed, primaryOff = walk.RGB(0x3D, 0x66, 0xB0), walk.RGB(0x30, 0x52, 0x90), walk.RGB(0x3A, 0x44, 0x55)
}

var (
	dwmapi                    = windows.NewLazySystemDLL("dwmapi.dll")
	procDwmSetWindowAttribute = dwmapi.NewProc("DwmSetWindowAttribute")
	comctl32                  = windows.NewLazySystemDLL("comctl32.dll")
	procSetWindowSubclass     = comctl32.NewProc("SetWindowSubclass")
	procDefSubclassProc       = comctl32.NewProc("DefSubclassProc")
	darkSubclassProc          = windows.NewCallback(darkSubclass)
	darkBrush                 win.HBRUSH
	darkSubclassed            = map[win.HWND]bool{}
)

const (
	dwmUseImmersiveDarkMode    = 20 // Windows 11 and Windows 10 20H1
	dwmUseImmersiveDarkModeOld = 19 // earlier Windows 10
)

// themeForm darkens a window after Create: its title bar, its native
// controls, and the text colors walk leaves at the system default.
func themeForm(form walk.Form) {
	if !darkTheme || highContrast {
		return
	}
	on := int32(1)
	if hr, _, _ := procDwmSetWindowAttribute.Call(uintptr(form.Handle()), dwmUseImmersiveDarkMode, uintptr(unsafe.Pointer(&on)), 4); hr != 0 {
		procDwmSetWindowAttribute.Call(uintptr(form.Handle()), dwmUseImmersiveDarkModeOld, uintptr(unsafe.Pointer(&on)), 4)
	}
	if darkBrush == 0 {
		darkBrush = win.CreateBrushIndirect(&win.LOGBRUSH{LbStyle: win.BS_SOLID, LbColor: win.COLORREF(base100)})
	}
	if form.Background() == nil {
		form.SetBackground(solidBrush(base100))
	}
	themeChildren(form)
}

// themeChildren darkens the controls under root, for widgets built after
// their window was themed.
func themeChildren(root walk.Window) {
	if !darkTheme || highContrast {
		return
	}
	forEachWindow(root, darkenWidget)
	darkenNative(root.Handle())
}

var brushes = map[walk.Color]*walk.SolidColorBrush{}

// solidBrush shares one brush per color for the life of the process.
func solidBrush(c walk.Color) *walk.SolidColorBrush {
	if b, ok := brushes[c]; ok {
		return b
	}
	b, _ := walk.NewSolidColorBrush(c)
	brushes[c] = b
	return b
}

// darkenWidget sets the light text and dark fill walk would take from the
// system colors.
func darkenWidget(w walk.Window) {
	type colored interface {
		TextColor() walk.Color
		SetTextColor(walk.Color)
	}
	switch w.(type) {
	case *walk.TabPage:
		w.SetBackground(solidBrush(base100)) // walk paints pages with the light tab theme
	case *walk.LineEdit, *walk.NumberEdit, *walk.TextEdit:
		if w.Background() == nil {
			w.SetBackground(solidBrush(base100))
		}
	}
	if c, ok := w.(colored); ok && c.TextColor() == 0 {
		c.SetTextColor(contentInk)
	}
}

// darkenNative gives the native controls under root the dark Windows themes,
// and subclasses their parents to set the text colors those themes leave.
func darkenNative(root win.HWND) {
	subclassDark(root)
	win.EnumChildWindows(root, darkenChildProc, 0)
}

// One callback for every enumeration: Windows callbacks are never freed.
var darkenChildProc = windows.NewCallback(darkenChild)

func darkenChild(hwnd win.HWND, _ uintptr) uintptr {
	subclassDark(win.GetParent(hwnd))
	style := uint32(win.GetWindowLong(hwnd, win.GWL_STYLE))
	switch className(hwnd) {
	case "Button":
		switch style & 0x0F { // BS_TYPEMASK
		case win.BS_GROUPBOX, win.BS_CHECKBOX, win.BS_AUTOCHECKBOX, win.BS_RADIOBUTTON, win.BS_AUTORADIOBUTTON,
			win.BS_3STATE, win.BS_AUTO3STATE:
			// Themed, these draw their text black whatever the parent says.
			setTheme(hwnd, "", "")
		default:
			setTheme(hwnd, "DarkMode_Explorer", "")
		}
		switch style & 0x0F {
		case win.BS_GROUPBOX:
			subclassFrame(hwnd, frameGroup)
		case win.BS_PUSHBUTTON, win.BS_DEFPUSHBUTTON:
			subclassFrame(hwnd, frameButton)
		}
	case "Edit":
		if style&win.ES_MULTILINE != 0 {
			setTheme(hwnd, "DarkMode_Explorer", "")
		} else {
			setTheme(hwnd, "DarkMode_CFD", "")
		}
		subclassFrame(hwnd, frameNonClient)
	case "ComboBox":
		setTheme(hwnd, "DarkMode_CFD", "")
		subclassFrame(hwnd, frameClient)
	case "SysListView32":
		setTheme(hwnd, "DarkMode_Explorer", "")
		win.SendMessage(hwnd, win.LVM_SETBKCOLOR, 0, uintptr(base100))
		win.SendMessage(hwnd, win.LVM_SETTEXTBKCOLOR, 0, uintptr(base100))
		win.SendMessage(hwnd, win.LVM_SETTEXTCOLOR, 0, uintptr(contentInk))
	case "SysHeader32":
		setTheme(hwnd, "DarkMode_ItemsView", "")
	case "SysTreeView32":
		setTheme(hwnd, "DarkMode_Explorer", "")
		win.SendMessage(hwnd, win.TVM_SETBKCOLOR, 0, uintptr(base100))
		win.SendMessage(hwnd, win.TVM_SETTEXTCOLOR, 0, uintptr(contentInk))
	case "SysTabControl32":
		// No dark tab theme exists: the parent draws the labels (darkTab).
		win.SetWindowLong(hwnd, win.GWL_STYLE, int32(style|win.TCS_OWNERDRAWFIXED))
		win.InvalidateRect(hwnd, nil, true)
	case "ScrollBar":
		setTheme(hwnd, "DarkMode_Explorer", "")
	}
	return 1
}

// How a control's light outline is redrawn in the card border color.
const (
	frameGroup     = iota + 1 // group box: frame and title painted here
	frameClient               // combo box: outline drawn over the client edge
	frameNonClient            // edit: outline drawn over the non-client border
	frameButton               // push button: outline drawn one pixel in
)

var (
	darkFrameProc  = windows.NewCallback(darkFrame)
	frameBrush     win.HBRUSH
	primaryButtons = map[win.HWND]bool{} // filled buttons keep no outline
	procFrameRect  = windows.NewLazySystemDLL("user32.dll").NewProc("FrameRect")
	procWindowDC   = windows.NewLazySystemDLL("user32.dll").NewProc("GetWindowDC")
	procTextLength = windows.NewLazySystemDLL("user32.dll").NewProc("GetWindowTextLengthW")
	procWindowText = windows.NewLazySystemDLL("user32.dll").NewProc("GetWindowTextW")
)

func subclassFrame(hwnd win.HWND, kind uintptr) {
	if frameBrush == 0 {
		frameBrush = win.CreateBrushIndirect(&win.LOGBRUSH{LbStyle: win.BS_SOLID, LbColor: win.COLORREF(cardLine)})
	}
	procSetWindowSubclass.Call(uintptr(hwnd), darkFrameProc, 2, kind)
	win.RedrawWindow(hwnd, nil, 0, win.RDW_INVALIDATE|win.RDW_FRAME|win.RDW_ERASE)
}

// darkFrame replaces the near-white outlines of the dark Windows themes with
// the folder-pair card border.
func darkFrame(hwnd, msg, wParam, lParam, _, kind uintptr) uintptr {
	h := win.HWND(hwnd)
	switch uint32(msg) {
	case win.WM_PAINT:
		if kind == frameGroup {
			var ps win.PAINTSTRUCT
			paintGroup(h, win.BeginPaint(h, &ps))
			win.EndPaint(h, &ps)
			return 0
		}
	case win.WM_PRINTCLIENT:
		if kind == frameGroup {
			paintGroup(h, win.HDC(wParam))
			return 0
		}
	}
	result, _, _ := procDefSubclassProc.Call(hwnd, msg, wParam, lParam)
	switch uint32(msg) {
	// Buttons also draw outside WM_PAINT: on a new text or state, and in
	// their hover animation.
	case win.WM_PAINT, win.WM_ENABLE, win.WM_SETFOCUS, win.WM_KILLFOCUS, win.WM_SETTEXT, win.WM_TIMER,
		win.BM_SETSTATE, win.BM_SETSTYLE, win.WM_UPDATEUISTATE, win.WM_MOUSEMOVE, win.WM_MOUSELEAVE,
		win.WM_LBUTTONUP, win.WM_CAPTURECHANGED:
		switch {
		case kind == frameClient:
			outlineWindow(h, 0, frameBrush, 0)
		case kind == frameButton && !primaryButtons[h]:
			outlineButton(h)
		}
	case win.WM_NCPAINT:
		if kind == frameNonClient {
			outlineWindow(h, 0, frameBrush, darkBrush)
		}
	case win.WM_NCDESTROY:
		delete(primaryButtons, h)
	}
	return result
}

var procGetPixel = windows.NewLazySystemDLL("gdi32.dll").NewProc("GetPixel")

// outlineButton replaces the 2 px light edge of the dark button theme: the
// card border outside, then the button's own face color, read after it
// painted so hover and pressed states keep theirs.
func outlineButton(hwnd win.HWND) {
	var bounds win.RECT
	win.GetWindowRect(hwnd, &bounds)
	dcHandle, _, _ := procWindowDC.Call(uintptr(hwnd))
	dc := win.HDC(dcHandle)
	defer win.ReleaseDC(hwnd, dc)
	face, _, _ := procGetPixel.Call(uintptr(dc), 4, uintptr((bounds.Bottom-bounds.Top)/2))
	if face == 0xFFFFFFFF { // CLR_INVALID
		return
	}
	rect := win.RECT{Right: bounds.Right - bounds.Left, Bottom: bounds.Bottom - bounds.Top}
	procFrameRect.Call(uintptr(dc), uintptr(unsafe.Pointer(&rect)), uintptr(frameBrush))
	brush := win.CreateBrushIndirect(&win.LOGBRUSH{LbStyle: win.BS_SOLID, LbColor: win.COLORREF(face)})
	defer win.DeleteObject(win.HGDIOBJ(brush))
	for range 2 { // the edge, then its rounded corners
		rect = win.RECT{Left: rect.Left + 1, Top: rect.Top + 1, Right: rect.Right - 1, Bottom: rect.Bottom - 1}
		procFrameRect.Call(uintptr(dc), uintptr(unsafe.Pointer(&rect)), uintptr(brush))
	}
}

// outlineWindow draws a 1 px frame inset pixels inside the window; with
// inner it also fills the next pixel in, the rest of a 2 px client edge.
func outlineWindow(hwnd win.HWND, inset int32, line, inner win.HBRUSH) {
	var bounds win.RECT
	win.GetWindowRect(hwnd, &bounds)
	rect := win.RECT{Left: inset, Top: inset, Right: bounds.Right - bounds.Left - inset, Bottom: bounds.Bottom - bounds.Top - inset}
	dcHandle, _, _ := procWindowDC.Call(uintptr(hwnd))
	dc := win.HDC(dcHandle)
	defer win.ReleaseDC(hwnd, dc)
	procFrameRect.Call(uintptr(dc), uintptr(unsafe.Pointer(&rect)), uintptr(line))
	if inner != 0 && win.GetWindowLong(hwnd, win.GWL_EXSTYLE)&win.WS_EX_CLIENTEDGE != 0 {
		rect = win.RECT{Left: rect.Left + 1, Top: rect.Top + 1, Right: rect.Right - 1, Bottom: rect.Bottom - 1}
		procFrameRect.Call(uintptr(dc), uintptr(unsafe.Pointer(&rect)), uintptr(inner))
	}
}

// paintGroup draws a group box: a 1 px frame through the middle of the title
// line and the title on the surface. It fills nothing else, so the controls
// inside are never painted over.
func paintGroup(hwnd win.HWND, dc win.HDC) {
	var rect win.RECT
	win.GetClientRect(hwnd, &rect)
	font := win.HGDIOBJ(win.SendMessage(hwnd, win.WM_GETFONT, 0, 0))
	old := win.SelectObject(dc, font)
	defer win.SelectObject(dc, old)
	n, _, _ := procTextLength.Call(uintptr(hwnd))
	length := int32(n)
	title := make([]uint16, length+1)
	procWindowText.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&title[0])), uintptr(length+1))
	var size win.SIZE
	win.GetTextExtentPoint32(dc, &title[0], length, &size)
	if length == 0 {
		x := []uint16{'X'}
		var line win.SIZE
		win.GetTextExtentPoint32(dc, &x[0], 1, &line)
		size.CY = line.CY
	}
	frame := win.RECT{Left: rect.Left, Top: rect.Top + size.CY/2, Right: rect.Right, Bottom: rect.Bottom}
	procFrameRect.Call(uintptr(dc), uintptr(unsafe.Pointer(&frame)), uintptr(frameBrush))
	if length == 0 {
		return
	}
	pad := size.CY / 4
	label := win.RECT{Left: rect.Left + 2*pad, Top: rect.Top, Right: rect.Left + 4*pad + size.CX, Bottom: rect.Top + size.CY}
	procFillRect.Call(uintptr(dc), uintptr(unsafe.Pointer(&label)), uintptr(darkBrush))
	win.SetBkMode(dc, win.TRANSPARENT)
	win.SetTextColor(dc, win.COLORREF(contentInk))
	if !win.IsWindowEnabled(hwnd) {
		win.SetTextColor(dc, win.COLORREF(mutedText))
	}
	win.TextOut(dc, label.Left+pad, label.Top, &title[0], length)
}

const odtTab = 101 // ODT_TAB

var (
	tabBrush win.HBRUSH // fill of the tabs that are not selected
)

// darkTab draws one owner-drawn tab label: the selected tab in the page
// color, the others in the canvas color.
func darkTab(item *win.DRAWITEMSTRUCT) {
	if tabBrush == 0 {
		tabBrush = win.CreateBrushIndirect(&win.LOGBRUSH{LbStyle: win.BS_SOLID, LbColor: win.COLORREF(base200)})
	}
	selected := int32(win.SendMessage(item.HwndItem, win.TCM_GETCURSEL, 0, 0)) == item.ItemID
	fill, ink := tabBrush, mutedText
	if selected {
		fill, ink = darkBrush, contentInk
	}
	procFillRect.Call(uintptr(item.HDC), uintptr(unsafe.Pointer(&item.RcItem)), uintptr(fill))
	buf := make([]uint16, 128)
	tab := win.TCITEM{Mask: win.TCIF_TEXT, PszText: &buf[0], CchTextMax: int32(len(buf))}
	win.SendMessage(item.HwndItem, win.TCM_GETITEM, uintptr(item.ItemID), uintptr(unsafe.Pointer(&tab)))
	win.SetBkMode(item.HDC, win.TRANSPARENT)
	win.SetTextColor(item.HDC, win.COLORREF(ink))
	rect := item.RcItem
	win.DrawTextEx(item.HDC, &buf[0], -1, &rect, win.DT_CENTER|win.DT_VCENTER|win.DT_SINGLELINE|win.DT_NOPREFIX, nil)
}

func className(hwnd win.HWND) string {
	buf := make([]uint16, 64)
	n, _ := win.GetClassName(hwnd, &buf[0], len(buf))
	return syscall.UTF16ToString(buf[:n])
}

func setTheme(hwnd win.HWND, app, idList string) {
	a, _ := syscall.UTF16PtrFromString(app)
	if idList == "" && app != "" {
		win.SetWindowTheme(hwnd, a, nil)
		return
	}
	l, _ := syscall.UTF16PtrFromString(idList)
	win.SetWindowTheme(hwnd, a, l)
}

func subclassDark(hwnd win.HWND) {
	if hwnd == 0 || darkSubclassed[hwnd] {
		return
	}
	darkSubclassed[hwnd] = true
	procSetWindowSubclass.Call(uintptr(hwnd), darkSubclassProc, 1, 0)
}

// darkSubclass runs walk's handling first, then sets light text for the
// buttons and combo box parts walk leaves alone.
func darkSubclass(hwnd, msg, wParam, lParam, _, _ uintptr) uintptr {
	result, _, _ := procDefSubclassProc.Call(hwnd, msg, wParam, lParam)
	switch uint32(msg) {
	case win.WM_NCDESTROY:
		delete(darkSubclassed, win.HWND(hwnd))
	case win.WM_DRAWITEM:
		// lParam points to the DRAWITEMSTRUCT.
		if item := *(**win.DRAWITEMSTRUCT)(unsafe.Pointer(&lParam)); item.CtlType == odtTab {
			darkTab(item)
			return 1
		}
	case win.WM_CTLCOLORSTATIC, win.WM_CTLCOLORBTN:
		if className(win.HWND(lParam)) == "Button" {
			win.SetTextColor(win.HDC(wParam), win.COLORREF(contentInk))
			if result == 0 {
				win.SetBkColor(win.HDC(wParam), win.COLORREF(base100))
				result = uintptr(darkBrush)
			}
		}
	case win.WM_CTLCOLOREDIT, win.WM_CTLCOLORLISTBOX:
		child := win.HWND(lParam)
		if result == 0 || className(child) == "ComboLBox" || className(win.GetParent(child)) == "ComboBox" {
			win.SetTextColor(win.HDC(wParam), win.COLORREF(contentInk))
			win.SetBkColor(win.HDC(wParam), win.COLORREF(base100))
			result = uintptr(darkBrush)
		}
	}
	return result
}
