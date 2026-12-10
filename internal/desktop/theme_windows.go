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
	case "Edit":
		if style&win.ES_MULTILINE != 0 {
			setTheme(hwnd, "DarkMode_Explorer", "")
		} else {
			setTheme(hwnd, "DarkMode_CFD", "")
		}
	case "ComboBox":
		setTheme(hwnd, "DarkMode_CFD", "")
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
