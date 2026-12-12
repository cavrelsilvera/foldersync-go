package desktop

import (
	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

// transferTone picks the color of a transfer row and its progress bar.
type transferTone int

const (
	toneUpload transferTone = iota
	toneDownload
	toneDone
	toneFailed
	toneStopped
	tonePaused
)

func (t transferTone) color() walk.Color {
	switch t {
	case toneDownload:
		return infoInk
	case toneDone:
		return successInk
	case toneFailed:
		return errorInk
	case toneStopped:
		return warningInk
	case tonePaused:
		return mutedText
	default:
		return primaryInk
	}
}

// Bar thickness at 96 DPI.
const (
	meterThickness = 6 // the overall bar
	cellThickness  = 4 // bars in the Status column
)

// transferMeter is a flat progress bar. With showPercent set it prints the
// percentage at its right end.
type transferMeter struct {
	control     *walk.CustomWidget
	value       int // 0–1000
	tone        transferTone
	height      int // control height; the bar is meterThickness, centered
	showPercent bool
	font        *walk.Font
}

func (m *transferMeter) widget() ui.CustomWidget {
	height := m.height
	if height == 0 {
		height = meterThickness
	}
	return ui.CustomWidget{
		AssignTo: &m.control, PaintPixels: releasingMeasure(m.paint), PaintMode: ui.PaintBuffered,
		InvalidatesOnResize: true, MinSize: ui.Size{Height: height}, MaxSize: ui.Size{Height: height},
	}
}

func (m *transferMeter) set(value int, tone transferTone) {
	if m.value != value || m.tone != tone {
		m.value, m.tone = value, tone
		m.control.Invalidate()
	}
}

func (m *transferMeter) paint(canvas *walk.Canvas, _ walk.Rectangle) error {
	bounds, dpi := m.control.ClientBoundsPixels(), canvas.DPI()
	background, err := walk.NewSolidColorBrush(backgroundBehind(m.control))
	if err != nil {
		return err
	}
	defer background.Dispose()
	if err := canvas.FillRectanglePixels(background, bounds); err != nil {
		return err
	}
	bar := bounds
	if m.showPercent {
		if m.font == nil {
			if m.font, err = walk.NewFont(uiSemibold, 10, strongStyle()); err != nil {
				return err
			}
		}
		label := walk.Rectangle{X: bounds.Width - scalePixels(52, dpi), Y: bounds.Y,
			Width: scalePixels(52, dpi), Height: bounds.Height}
		bar.Width = max(0, label.X-scalePixels(10, dpi))
		if err := canvas.DrawTextPixels(transferPercent(m.value), m.font, contentInk, label,
			walk.TextRight|walk.TextVCenter|walk.TextSingleLine); err != nil {
			return err
		}
	}
	return paintBar(canvas, centerBar(bar, scalePixels(meterThickness, dpi)), m.value, m.tone.color())
}

// backgroundBehind finds the color the widget sits on, so the meter blends
// into its panel instead of drawing its own box.
func backgroundBehind(w walk.Widget) walk.Color {
	var parent walk.Window = w.Parent()
	for parent != nil {
		switch brush := parent.Background().(type) {
		case *walk.SolidColorBrush:
			return brush.Color()
		case *walk.SystemColorBrush:
			return brush.Color()
		}
		widget, ok := parent.(walk.Widget)
		if !ok || widget.Parent() == nil {
			break
		}
		parent = widget.Parent()
	}
	return walk.Color(win.GetSysColor(win.COLOR_BTNFACE))
}

// centerBar returns a strip of the given thickness, centered vertically in bounds.
func centerBar(bounds walk.Rectangle, thickness int) walk.Rectangle {
	thickness = min(max(thickness, 1), bounds.Height)
	return walk.Rectangle{X: bounds.X, Y: bounds.Y + (bounds.Height-thickness)/2, Width: bounds.Width, Height: thickness}
}

// fillWidth is the filled share of a bar in whole pixels.
func fillWidth(width, value int) int {
	return max(width, 0) * min(max(value, 0), 1000) / 1000
}

// paintBar draws the filled share and the remaining track as two flat
// rectangles that meet exactly. Square ends stay crisp at every DPI, where
// GDI's rounded rectangles have jagged, un-antialiased corners.
func paintBar(canvas *walk.Canvas, bounds walk.Rectangle, value int, color walk.Color) error {
	if bounds.Width <= 0 || bounds.Height <= 0 {
		return nil
	}
	fill, track := bounds, bounds
	fill.Width = fillWidth(bounds.Width, value)
	track.X, track.Width = bounds.X+fill.Width, bounds.Width-fill.Width
	for _, part := range []struct {
		rect  walk.Rectangle
		color walk.Color
	}{{fill, color}, {track, base300}} {
		if part.rect.Width <= 0 {
			continue
		}
		brush, err := walk.NewSolidColorBrush(part.color)
		if err != nil {
			return err
		}
		err = canvas.FillRectanglePixels(brush, part.rect)
		brush.Dispose()
		if err != nil {
			return err
		}
	}
	return nil
}

func scalePixels(value, dpi int) int {
	if dpi <= 0 {
		dpi = 96
	}
	return value * dpi / 96
}
