package desktop

import (
	"github.com/lxn/walk"

	"foldersync/internal/config"
)

// Direction arrow size at 96 DPI. Drawn with lines rather than a font glyph,
// so the two-way arrow, which Inter lacks, matches the one-way ones.
const (
	arrowLength = 20
	arrowHead   = 5
	arrowGap    = 5 // each shaft of the two-way arrow from the middle
)

// arrowWidth is the room drawDirection needs across.
func arrowWidth(dpi int) int { return scalePixels(arrowLength, dpi) }

// drawDirection draws →, ← or ⇄ for a pair direction, centred in box.
func drawDirection(canvas *walk.Canvas, box walk.Rectangle, direction string, color walk.Color, dpi int) {
	brush, err := walk.NewSolidColorBrush(color)
	if err != nil {
		return
	}
	defer brush.Dispose()
	pen, err := walk.NewGeometricPen(walk.PenSolid|walk.PenCapSquare|walk.PenJoinMiter, max(2, scalePixels(2, dpi)), brush)
	if err != nil {
		return
	}
	defer pen.Dispose()
	length, head := scalePixels(arrowLength, dpi), scalePixels(arrowHead, dpi)
	left := box.X + (box.Width-length)/2
	right := left + length
	middle := box.Y + box.Height/2
	shaft := func(y, head int, toRight bool) {
		canvas.DrawLinePixels(pen, walk.Point{X: left, Y: y}, walk.Point{X: right, Y: y})
		tip, back := right, right-head
		if !toRight {
			tip, back = left, left+head
		}
		canvas.DrawPolylinePixels(pen, []walk.Point{{X: back, Y: y - head}, {X: tip, Y: y}, {X: back, Y: y + head}})
	}
	switch direction {
	case config.DirUpload:
		shaft(middle, head, true)
	case config.DirDownload:
		shaft(middle, head, false)
	default:
		gap := scalePixels(arrowGap, dpi)
		small := gap - max(1, scalePixels(1, dpi)) // heads stay clear of each other
		shaft(middle-gap, small, true)
		shaft(middle+gap, small, false)
	}
}
