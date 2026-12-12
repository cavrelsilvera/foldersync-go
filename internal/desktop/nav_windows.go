package desktop

import (
	"fmt"
	"syscall"

	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

// navRail is the left navigation: owner-drawn page names on the canvas
// color, with the current page tinted and marked by a primary bar. It keeps
// the CurrentIndex/SetCurrentIndex shape of the tab widget it replaces.
//
// Keyboard: Up, Down, Home and End move between pages while the rail has
// focus; Ctrl+Tab, Ctrl+Shift+Tab, Ctrl+Page Down and Ctrl+Page Up work
// anywhere in the window. walk runs shortcut actions before the dialog
// manager would take the arrow keys for itself.
type navRail struct {
	control *walk.CustomWidget
	titles  []string
	pages   []*walk.Composite
	refs    []**walk.Composite
	current int
	changed func()
	body    *walk.Font
	strong  *walk.Font
	title   *walk.Font
	logo    railLogo
}

// Rail geometry at 96 DPI.
const (
	railWidth      = 200
	railItemHeight = 40
	railTop        = 76 // below the app name
)

func (n *navRail) widget() ui.CustomWidget {
	return ui.CustomWidget{
		AssignTo: &n.control, PaintPixels: releasingMeasure(n.paint), PaintMode: ui.PaintBuffered, InvalidatesOnResize: true,
		MinSize: ui.Size{Width: railWidth}, MaxSize: ui.Size{Width: railWidth}, Style: win.WS_TABSTOP,
	}
}

// page turns a page description into one of the rail's stacked pages.
func (n *navRail) page(description ui.TabPage) ui.Composite {
	title, _ := description.Title.(string)
	n.titles = append(n.titles, title)
	// Each page gets its own pointer: an element of a growing slice moves.
	target := new(*walk.Composite)
	n.refs = append(n.refs, target)
	return ui.Composite{AssignTo: target, Layout: description.Layout, Children: description.Children,
		Visible: len(n.refs) == 1, StretchFactor: 1}
}

// attach wires input once the window exists.
func (n *navRail) attach(window *walk.MainWindow) {
	for _, ref := range n.refs {
		n.pages = append(n.pages, *ref)
	}
	// Without WS_CLIPCHILDREN a container fills its background over its
	// children before they paint, which shows as a flash on every page switch.
	clipChildren(window.Handle())
	if len(n.pages) > 0 {
		clipChildren(n.pages[0].Parent().Handle())
	}
	for _, page := range n.pages {
		clipChildren(page.Handle())
	}
	n.body, _ = walk.NewFont(uiFamily, 10, 0)
	n.strong, _ = walk.NewFont(uiSemibold, 10, strongStyle())
	n.title, _ = walk.NewFont(titleFamily(), 16, strongStyle())
	n.fitHeader()
	n.control.Disposing().Attach(func() {
		n.logo.dispose()
	})
	n.control.MouseDown().Attach(func(x, y int, button walk.MouseButton) {
		if button != walk.LeftButton {
			return
		}
		if i := n.itemAt(y); i >= 0 {
			n.SetCurrentIndex(i)
			n.control.SetFocus()
		}
	})
	n.control.FocusedChanged().Attach(func() { n.control.Invalidate() })
	n.control.Accessibility().SetRole(walk.AccRolePageTabList)
	step := func(delta int) func() {
		return func() { n.SetCurrentIndex((n.current + delta + len(n.pages)) % len(n.pages)) }
	}
	shortcut := func(list *walk.ActionList, key walk.Key, modifiers walk.Modifiers, run func()) {
		action := walk.NewAction()
		action.SetShortcut(walk.Shortcut{Modifiers: modifiers, Key: key})
		action.Triggered().Attach(run)
		list.Add(action)
	}
	rail := n.control.ShortcutActions()
	shortcut(rail, walk.KeyDown, 0, step(1))
	shortcut(rail, walk.KeyUp, 0, step(-1))
	shortcut(rail, walk.KeyHome, 0, func() { n.SetCurrentIndex(0) })
	shortcut(rail, walk.KeyEnd, 0, func() { n.SetCurrentIndex(len(n.pages) - 1) })
	all := window.ShortcutActions()
	shortcut(all, walk.KeyTab, walk.ModControl, step(1))
	shortcut(all, walk.KeyTab, walk.ModControl|walk.ModShift, step(-1))
	shortcut(all, walk.KeyNext, walk.ModControl, step(1))
	shortcut(all, walk.KeyPrior, walk.ModControl, step(-1))
	n.describe()
}

// fitHeader widens the rail when the logo and the app name need more than
// railWidth, so the name is never cut. Run it again after a DPI change.
func (n *navRail) fitHeader() {
	dpi := n.control.DPI()
	text := titleWidth("FolderSync", dpi)
	if text <= 0 {
		return
	}
	need := 2*scalePixels(20, dpi) + text + scalePixels(4, dpi) // side padding, border and slack
	if n.logo.at(dpi, contentInk) != nil {
		need += n.logo.size.Width + scalePixels(8, dpi)
	}
	width := max(railWidth, (need*96+dpi-1)/dpi)
	n.control.SetMinMaxSize(walk.Size{Width: width}, walk.Size{Width: width})
	n.control.RequestLayout()
}

// titleWidth is the width in pixels of text in the 16 pt title font at dpi.
// walk's MeasureTextPixels goes through a metafile and returns the bounds.
func titleWidth(text string, dpi int) int {
	var lf win.LOGFONT
	lf.LfHeight = -int32(win.MulDiv(16, int32(dpi), 72))
	if uiStrongBold {
		lf.LfWeight = win.FW_BOLD
	}
	face, err := syscall.UTF16FromString(titleFamily())
	if err != nil || len(face) > len(lf.LfFaceName) {
		return 0
	}
	copy(lf.LfFaceName[:], face)
	font := win.CreateFontIndirect(&lf)
	if font == 0 {
		return 0
	}
	defer win.DeleteObject(win.HGDIOBJ(font))
	dc := win.CreateCompatibleDC(0)
	defer win.DeleteDC(dc)
	old := win.SelectObject(dc, win.HGDIOBJ(font))
	defer win.SelectObject(dc, old)
	chars, _ := syscall.UTF16FromString(text)
	var size win.SIZE
	if !win.GetTextExtentPoint32(dc, &chars[0], int32(len(chars)-1), &size) {
		return 0
	}
	return int(size.CX)
}

func (n *navRail) CurrentIndex() int { return n.current }

func (n *navRail) SetCurrentIndex(index int) error {
	if index < 0 || index >= len(n.pages) {
		return fmt.Errorf("no page %d", index)
	}
	if index == n.current {
		return nil
	}
	// Show the new page before hiding the old one, so focus never lands
	// nowhere. Suspended, the page area never lays out both pages at once,
	// which would grow the window to fit their sum, and draws nothing until
	// the swap is done. Then it paints once, children included.
	host := n.pages[index].Parent()
	host.SetSuspended(true)
	n.pages[index].SetVisible(true)
	n.pages[n.current].SetVisible(false)
	host.SetSuspended(false)
	win.RedrawWindow(host.Handle(), nil, 0, win.RDW_INVALIDATE|win.RDW_ERASE|win.RDW_ALLCHILDREN|win.RDW_UPDATENOW)
	n.current = index
	n.control.Invalidate()
	n.describe()
	if n.changed != nil {
		n.changed()
	}
	return nil
}

func (n *navRail) describe() {
	n.control.Accessibility().SetName(n.titles[n.current] + ", page " + fmt.Sprint(n.current+1) + " of " + fmt.Sprint(len(n.titles)))
}

func (n *navRail) itemRect(i int, width, dpi int) walk.Rectangle {
	return walk.Rectangle{X: 0, Y: scalePixels(railTop+i*railItemHeight, dpi), Width: width - 1, Height: scalePixels(railItemHeight, dpi)}
}

func (n *navRail) itemAt(y int) int {
	dpi, width := n.control.DPI(), n.control.ClientBoundsPixels().Width
	for i := range n.titles {
		r := n.itemRect(i, width, dpi)
		if y >= r.Y && y < r.Y+r.Height {
			return i
		}
	}
	return -1
}

func (n *navRail) paint(canvas *walk.Canvas, _ walk.Rectangle) error {
	bounds, dpi := n.control.ClientBoundsPixels(), canvas.DPI()
	fillRect(canvas, bounds, base200)
	fillRect(canvas, walk.Rectangle{X: bounds.Width - 1, Y: 0, Width: 1, Height: bounds.Height}, base300)
	pad := scalePixels(20, dpi)
	header := walk.Rectangle{X: pad, Y: scalePixels(20, dpi), Width: bounds.Width - 2*pad, Height: scalePixels(32, dpi)}
	if logo := n.logo.at(dpi, contentInk); logo != nil {
		size := n.logo.size
		canvas.DrawImagePixels(logo, walk.Point{X: header.X, Y: header.Y + (header.Height-size.Height)/2})
		shift := size.Width + scalePixels(8, dpi)
		header.X, header.Width = header.X+shift, header.Width-shift
	}
	drawText(canvas, "FolderSync", n.title, contentInk, header, walk.TextVCenter)
	for i, title := range n.titles {
		item := n.itemRect(i, bounds.Width, dpi)
		font, ink := n.body, contentInk
		if i == n.current {
			selected := base100
			if highContrast {
				selected = selectedTint
			}
			fillRect(canvas, item, selected)
			fillRect(canvas, walk.Rectangle{X: item.X, Y: item.Y, Width: scalePixels(3, dpi), Height: item.Height}, primaryInk)
			font = n.strong
			if highContrast {
				ink = selectedInk
			}
			if n.control.Focused() && n.focusCuesShown() {
				paintFocusOutline(canvas, item, dpi)
			}
		}
		drawText(canvas, title, font, ink, walk.Rectangle{X: item.X + pad, Y: item.Y, Width: item.Width - 2*pad, Height: item.Height}, walk.TextVCenter)
	}
	return nil
}

// paintFocusOutline draws a 1 px primary frame just inside rect.
func paintFocusOutline(canvas *walk.Canvas, rect walk.Rectangle, dpi int) {
	inset, line := scalePixels(2, dpi), max(1, scalePixels(1, dpi))
	r := walk.Rectangle{X: rect.X + inset, Y: rect.Y + inset, Width: rect.Width - 2*inset, Height: rect.Height - 2*inset}
	for _, edge := range []walk.Rectangle{
		{X: r.X, Y: r.Y, Width: r.Width, Height: line},
		{X: r.X, Y: r.Y + r.Height - line, Width: r.Width, Height: line},
		{X: r.X, Y: r.Y, Width: line, Height: r.Height},
		{X: r.X + r.Width - line, Y: r.Y, Width: line, Height: r.Height},
	} {
		fillRect(canvas, edge, primaryInk)
	}
}

// focusCuesShown follows Windows: focus rectangles appear once the person
// uses the keyboard, not after a mouse click.
func (n *navRail) focusCuesShown() bool {
	return win.SendMessage(n.control.Handle(), win.WM_QUERYUISTATE, 0, 0)&win.UISF_HIDEFOCUS == 0
}

func clipChildren(hwnd win.HWND) {
	style := win.GetWindowLong(hwnd, win.GWL_STYLE)
	win.SetWindowLong(hwnd, win.GWL_STYLE, style|win.WS_CLIPCHILDREN)
}
