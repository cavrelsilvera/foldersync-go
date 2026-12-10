package desktop

import (
	"os"
	"path/filepath"
	"unsafe"

	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

// Design tokens. Flat surfaces, one accent, status colors only for text and
// small markers. loadTheme swaps them for system colors in high contrast.
var (
	base100, base200, base300  walk.Color // surfaces: content, canvas, lines
	contentInk, mutedText      walk.Color
	primaryInk, infoInk        walk.Color
	successInk, warningInk     walk.Color
	errorInk, selectedTint     walk.Color
	selectedInk                walk.Color
	cardSelected, cardLine     walk.Color // selected card surface and border
	inactiveTint, inactiveLine walk.Color // faint rose of an inactive card
	inactiveInk                walk.Color
	highContrast               bool
)

func init() { loadTheme() }

// loadTheme sets the tokens and reports whether high contrast changed.
func loadTheme() bool {
	hc := win.HIGHCONTRAST{}
	hc.CbSize = uint32(unsafe.Sizeof(hc))
	on := win.SystemParametersInfo(win.SPI_GETHIGHCONTRAST, hc.CbSize, unsafe.Pointer(&hc), 0) &&
		hc.DwFlags&win.HCF_HIGHCONTRASTON != 0
	changed := on != highContrast || base100 == 0
	highContrast = on
	if on {
		system := func(index int) walk.Color { return walk.Color(win.GetSysColor(index)) }
		base100, base200, base300 = system(win.COLOR_WINDOW), system(win.COLOR_BTNFACE), system(win.COLOR_WINDOWTEXT)
		contentInk, mutedText = system(win.COLOR_WINDOWTEXT), system(win.COLOR_WINDOWTEXT)
		primaryInk, infoInk = system(win.COLOR_HOTLIGHT), system(win.COLOR_HOTLIGHT)
		successInk, warningInk, errorInk = system(win.COLOR_WINDOWTEXT), system(win.COLOR_WINDOWTEXT), system(win.COLOR_WINDOWTEXT)
		selectedTint, selectedInk = system(win.COLOR_HIGHLIGHT), system(win.COLOR_HIGHLIGHTTEXT)
		cardSelected, cardLine = system(win.COLOR_WINDOW), system(win.COLOR_HIGHLIGHT)
		inactiveTint, inactiveLine, inactiveInk = system(win.COLOR_WINDOW), system(win.COLOR_GRAYTEXT), system(win.COLOR_GRAYTEXT)
		return changed
	}
	if darkTheme {
		base100, base200, base300 = walk.RGB(0x1D, 0x21, 0x28), walk.RGB(0x15, 0x18, 0x1D), walk.RGB(0x33, 0x39, 0x44)
		contentInk, mutedText = walk.RGB(0xE6, 0xE9, 0xEF), walk.RGB(0x9A, 0xA4, 0xB4)
		primaryInk, infoInk = walk.RGB(0x6E, 0x9B, 0xFF), walk.RGB(0x4F, 0xB8, 0xD4)
		successInk, warningInk, errorInk = walk.RGB(0x4C, 0xC3, 0x8A), walk.RGB(0xE5, 0xB4, 0x4F), walk.RGB(0xFF, 0x7B, 0x72)
		selectedTint, selectedInk = walk.RGB(0x27, 0x31, 0x40), contentInk
		cardSelected, cardLine = walk.RGB(0x23, 0x2B, 0x37), walk.RGB(0x3D, 0x4E, 0x6B)
		inactiveTint, inactiveLine, inactiveInk = walk.RGB(0x2B, 0x21, 0x24), walk.RGB(0x4D, 0x36, 0x3B), walk.RGB(0xD3, 0x9C, 0xA3)
		darkenLocalColors()
		return changed
	}
	base100, base200, base300 = walk.RGB(0xFF, 0xFF, 0xFF), walk.RGB(0xF4, 0xF5, 0xF7), walk.RGB(0xE2, 0xE5, 0xEA)
	contentInk, mutedText = walk.RGB(0x1C, 0x23, 0x30), walk.RGB(0x68, 0x70, 0x7F)
	primaryInk, infoInk = walk.RGB(0x2B, 0x59, 0xD9), walk.RGB(0x0E, 0x74, 0x90)
	successInk, warningInk, errorInk = walk.RGB(0x1F, 0x8A, 0x5B), walk.RGB(0xB2, 0x6B, 0x00), walk.RGB(0xC7, 0x37, 0x2F)
	selectedTint, selectedInk = walk.RGB(0xF2, 0xF5, 0xFB), contentInk
	cardSelected, cardLine = walk.RGB(0xF7, 0xF9, 0xFD), walk.RGB(0xC9, 0xD3, 0xE6)
	inactiveTint, inactiveLine, inactiveInk = walk.RGB(0xFD, 0xF7, 0xF7), walk.RGB(0xEE, 0xDC, 0xDC), walk.RGB(0x9C, 0x6F, 0x6F)
	lightenLocalColors()
	return changed
}

// titleFamily is Segoe UI Variable Display Semibold where Windows has it.
// GDI lists that instance under a name cut to 31 characters.
func titleFamily() string {
	if uiFamily != "Segoe UI" && uiFamily != "Segoe UI Variable Text" {
		return uiSemibold
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("WINDIR"), "Fonts", "SegUIVar.ttf")); err == nil {
		return "Segoe UI Variable Display Semib"
	}
	return uiSemibold
}

// Type and spacing at 96 DPI, on an 8/12/16 pixel rhythm.
var (
	pageMargins = ui.Margins{Left: 24, Top: 20, Right: 24, Bottom: 16}
	titleFont   = ui.Font{Family: titleFamily(), PointSize: 16}
	primaryFont = ui.Font{Family: uiSemibold, PointSize: 10}
	sectionFont = ui.Font{Family: uiSemibold, PointSize: 11}
	captionFont = ui.Font{Family: uiFamily, PointSize: 9}
)

// Table row heights at 96 DPI.
const (
	tableRowHeight    = 36
	transferRowHeight = 36
	activityRowHeight = 32
)

// setRowHeight makes table rows taller. A list view sizes its rows to fit its
// small image list, so a 1-pixel-wide image list of the wanted height does it.
// Each list view owns and destroys its own image list.
func setRowHeight(table *walk.TableView, rowHeight int) {
	height := int32(scalePixels(rowHeight, table.DPI()) - 1) // rows are one pixel taller than the image
	for child := win.GetWindow(table.Handle(), win.GW_CHILD); child != 0; child = win.GetWindow(child, win.GW_HWNDNEXT) {
		if list := win.ImageList_Create(1, height, win.ILC_COLOR32, 0, 1); list != 0 {
			if old := win.SendMessage(child, win.LVM_SETIMAGELIST, win.LVSIL_SMALL, uintptr(list)); old != 0 {
				win.ImageList_Destroy(win.HIMAGELIST(old))
			}
		}
	}
}

// followDPI runs apply again whenever form moves to a monitor with another
// scale. Windows resizes the window after WM_DPICHANGED, and walk has then
// already rescaled fonts and layout, so the size change is the cue.
func followDPI(form walk.Form, apply func()) {
	dpi := form.DPI()
	form.SizeChanged().Attach(func() {
		if now := form.DPI(); now != dpi {
			dpi = now
			apply()
		}
	})
}

// buttonTextMargin is the padding around a push button's label in pixels.
func buttonTextMargin(dpi int) win.RECT {
	horizontal, vertical := int32(scalePixels(12, dpi)), int32(scalePixels(3, dpi))
	return win.RECT{Left: horizontal, Top: vertical, Right: horizontal, Bottom: vertical}
}

// padButtons widens the label margins of every push button below root, so
// buttons stop hugging their text. The ideal size the layout reads from
// Windows includes the margin, so buttons that change text stay padded.
func padButtons(root walk.Window) {
	forEachWindow(root, func(w walk.Window) {
		if button, ok := w.(*walk.PushButton); ok {
			margin := buttonTextMargin(button.DPI())
			button.SendMessage(win.BCM_SETTEXTMARGIN, 0, uintptr(unsafe.Pointer(&margin)))
		}
	})
}

func forEachWindow(w walk.Window, visit func(walk.Window)) {
	visit(w)
	switch parent := w.(type) {
	case *walk.TabWidget:
		for i := 0; i < parent.Pages().Len(); i++ {
			forEachWindow(parent.Pages().At(i), visit)
		}
	case walk.Container:
		for i := 0; i < parent.Children().Len(); i++ {
			forEachWindow(parent.Children().At(i), visit)
		}
	}
}

// applyStyle sets the sizes Windows does not scale on its own. It runs after
// creation and again on every DPI change.
func (d *desktop) applyStyle() {
	padButtons(d.window)

	setRowHeight(d.transfers.table, transferRowHeight)
	setRowHeight(d.activity.table, activityRowHeight)
	d.window.RequestLayout()
}

// styleDialog pads a dialog's buttons and keeps them padded on DPI changes.
// It runs before the dialog moves to its owner's monitor, which can change
// the dialog's DPI.
func styleDialog(dialog *walk.Dialog) {
	restyle := func() {
		padButtons(dialog)
		dialog.RequestLayout()
	}
	restyle()
	followDPI(dialog, restyle)
}
