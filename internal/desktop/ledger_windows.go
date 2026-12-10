package desktop

import (
	"github.com/lxn/walk"
	"github.com/lxn/win"
)

// ledgerCell is what one table cell shows. The ledger paints every cell
// itself, so the list view only supplies rows, columns and selection.
type ledgerCell struct {
	text   string
	sub    string     // muted second line
	ink    walk.Color // text color; zero means content
	strong bool
	link   bool
	bar    bool // in-flight file: a thin bar with the percentage
	value  int  // bar fill, 0–1000
}

// ledger draws a table as a quiet list: white rows, a hairline between
// them, a tinted selection, and a header
// on the canvas color with muted captions.
type ledger struct {
	table                       *walk.TableView
	cell                        func(row, col int) ledgerCell
	body, strong, caption, link *walk.Font
	// sorted, when set, makes the header clickable and marks the sorted column.
	sorted func() (col int, descending bool)
}

const headerHeight = 32 // at 96 DPI

func newLedger(cell func(row, col int) ledgerCell) *ledger {
	l := &ledger{cell: cell}
	// walk.NewFont hands out one shared, cached font per family and size,
	// also used by every dialog. Never dispose these: the other controls
	// would be left with a deleted font and fall back to the System font.
	l.body, _ = walk.NewFont("Segoe UI", 10, 0)
	l.strong, _ = walk.NewFont("Segoe UI Semibold", 10, 0)
	l.caption, _ = walk.NewFont("Segoe UI", 9, 0)
	l.link, _ = walk.NewFont("Segoe UI", 10, walk.FontUnderline)
	return l
}

// attach finishes the table after creation: no border, gridlines or focus
// rectangle, and fonts released with the table.
func (l *ledger) attach(table *walk.TableView) {
	l.table = table
	table.SetGridlines(false)
	table.SetAlternatingRowBG(false)
	style := win.GetWindowLong(table.Handle(), win.GWL_STYLE)
	win.SetWindowLong(table.Handle(), win.GWL_STYLE, style&^win.WS_BORDER)
	win.SetWindowPos(table.Handle(), 0, 0, 0, 0, 0,
		win.SWP_NOMOVE|win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_NOACTIVATE|win.SWP_FRAMECHANGED)
	for child := win.GetWindow(table.Handle(), win.GW_CHILD); child != 0; child = win.GetWindow(child, win.GW_HWNDNEXT) {
		win.SendMessage(child, win.WM_CHANGEUISTATE, uintptr(win.MAKELONG(win.UIS_SET, win.UISF_HIDEFOCUS)), 0)
		// A flat header unless the page sorts on header clicks.
		if l.sorted == nil {
			win.SetWindowLong(child, win.GWL_STYLE, win.GetWindowLong(child, win.GWL_STYLE)|win.LVS_NOSORTHEADER)
		}
	}
}

func (l *ledger) styleCell(style *walk.CellStyle) {
	if l.table == nil || style.Col() < 0 {
		return
	}
	canvas := style.Canvas()
	if canvas == nil {
		return
	}
	bounds, dpi := style.BoundsPixels(), canvas.DPI()
	if style.Row() < 0 {
		l.paintHeader(canvas, style.Col(), bounds, dpi)
		return
	}
	if style.Col() == 0 {
		// The first cell's rectangle can span the whole row.
		if width := l.table.IntFrom96DPI(l.table.Columns().At(0).Width()); bounds.Width > width+scalePixels(4, dpi) {
			bounds.Width = width
		}
	}
	selected := style.Row() == l.table.CurrentIndex()
	background := base100
	if selected {
		background = selectedTint
	}
	// One pixel past the right edge covers the seam between cells.
	fillRect(canvas, walk.Rectangle{X: bounds.X, Y: bounds.Y, Width: bounds.Width + 1, Height: bounds.Height}, background)
	fillRect(canvas, walk.Rectangle{X: bounds.X, Y: bounds.Y + bounds.Height - 1, Width: bounds.Width + 1, Height: 1}, base300)
	c := l.cell(style.Row(), style.Col())
	if paintedCell != nil {
		paintedCell(style.Row(), style.Col(), c.text)
	}
	left, pad := scalePixels(12, dpi), scalePixels(12, dpi)
	if style.Col() == 0 {
		left = scalePixels(16, dpi)
	}
	area := walk.Rectangle{X: bounds.X + left, Y: bounds.Y, Width: bounds.Width - left - pad, Height: bounds.Height - 1}
	if area.Width <= 0 {
		return
	}
	ink, muted := c.ink, mutedText
	if ink == 0 {
		ink = contentInk
	}
	if selected && highContrast {
		ink, muted = selectedInk, selectedInk
	}
	align := walk.TextLeft
	if l.table.Columns().At(style.Col()).Alignment() == walk.AlignFar {
		align = walk.TextRight
	}
	font := l.body
	switch {
	case c.strong:
		font = l.strong
	case c.link:
		font = l.link
	}
	switch {
	case c.bar:
		l.paintProgress(canvas, area, c, ink, dpi)
	case c.sub != "":
		top := walk.Rectangle{X: area.X, Y: area.Y, Width: area.Width, Height: area.Height/2 + scalePixels(1, dpi)}
		bottom := walk.Rectangle{X: area.X, Y: top.Y + top.Height, Width: area.Width, Height: area.Height - top.Height}
		drawText(canvas, c.text, font, ink, top, align|walk.TextBottom)
		drawText(canvas, c.sub, l.caption, muted, bottom, align|walk.TextTop)
	default:
		drawText(canvas, c.text, font, ink, area, align|walk.TextVCenter)
	}
}

// paintProgress draws a 4 px bar with the percentage after it.
func (l *ledger) paintProgress(canvas *walk.Canvas, area walk.Rectangle, c ledgerCell, ink walk.Color, dpi int) {
	textWidth, gap := scalePixels(44, dpi), scalePixels(10, dpi)
	label := walk.Rectangle{X: area.X + area.Width - textWidth, Y: area.Y, Width: textWidth, Height: area.Height}
	text := c.text
	if text == "" {
		text = transferPercent(c.value)
	}
	drawText(canvas, text, l.body, contentInk, label, walk.TextRight|walk.TextVCenter)
	bar := walk.Rectangle{X: area.X, Y: area.Y, Width: label.X - gap - area.X, Height: area.Height}
	paintBar(canvas, centerBar(bar, scalePixels(cellThickness, dpi)), c.value, ink)
}

func (l *ledger) paintHeader(canvas *walk.Canvas, col int, bounds walk.Rectangle, dpi int) {
	fillRect(canvas, bounds, base200)
	fillRect(canvas, walk.Rectangle{X: bounds.X, Y: bounds.Y + bounds.Height - 1, Width: bounds.Width + 1, Height: 1}, base300)
	// A short divider keeps the resize handle findable without gridlines.
	inset := bounds.Height / 3
	fillRect(canvas, walk.Rectangle{X: bounds.X + bounds.Width - 1, Y: bounds.Y + inset, Width: 1, Height: bounds.Height - 2*inset}, base300)
	column := l.table.Columns().At(col)
	left, pad := scalePixels(12, dpi), scalePixels(12, dpi)
	if col == 0 {
		left = scalePixels(16, dpi)
	}
	align := walk.TextLeft
	if column.Alignment() == walk.AlignFar {
		align = walk.TextRight
	}
	area := walk.Rectangle{X: bounds.X + left, Y: bounds.Y, Width: bounds.Width - left - pad, Height: bounds.Height - 1}
	title := column.Title()
	if l.sorted != nil {
		if sortedCol, descending := l.sorted(); sortedCol == col {
			title += map[bool]string{false: " ↑", true: " ↓"}[descending]
		}
	}
	drawText(canvas, title, l.caption, mutedText, area, align|walk.TextVCenter)
}

func fillRect(canvas *walk.Canvas, rect walk.Rectangle, color walk.Color) {
	if rect.Width <= 0 || rect.Height <= 0 {
		return
	}
	if brush, err := walk.NewSolidColorBrush(color); err == nil {
		canvas.FillRectanglePixels(brush, rect)
		brush.Dispose()
	}
}

func drawText(canvas *walk.Canvas, text string, font *walk.Font, color walk.Color, rect walk.Rectangle, format walk.DrawTextFormat) {
	if text == "" || font == nil || rect.Width <= 0 {
		return
	}
	canvas.DrawTextPixels(text, font, color, rect, format|walk.TextSingleLine|walk.TextEndEllipsis|walk.TextNoPrefix)
}

// systemHeaderHeight is the header height in pixels for the primary
// monitor. walk takes it once, at creation.
func systemHeaderHeight() int {
	dc := win.GetDC(0)
	defer win.ReleaseDC(0, dc)
	return scalePixels(headerHeight, int(win.GetDeviceCaps(dc, win.LOGPIXELSY)))
}

// fit keeps the last column stretched after the rows change. Tables take
// the page's spare height; tableFloor is their minimum.
func (l *ledger) fit(rows, rowHeight int) {
	if l.table == nil {
		return
	}
	// A scrollbar shown while the rows changed leaves the last column short.
	table := l.table
	table.Synchronize(func() { table.StretchLastColumn() })
}

// tableFloor is the height of a header and six rows at 96 DPI.
func tableFloor(rowHeight int) int { return headerHeight + 6*rowHeight + 2 }

// paintedCell lets tests see what each cell last drew.
var paintedCell func(row, col int, text string)
