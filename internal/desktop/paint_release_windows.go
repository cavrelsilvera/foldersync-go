package desktop

import "github.com/lxn/walk"

// releasingMeasure wraps the paint func of a buffered CustomWidget.
//
// walk paints a PaintBuffered widget on a canvas it never disposes, and
// MeasureTextPixels opens an enhanced metafile on that canvas the first time
// it measures. Each paint that measured text therefore leaked one GDI object.
// The pair cards repaint every second while a retry counts down, so after a
// few hours the process ran out of GDI objects: measuring failed and returned
// zero widths, which left names, tags, folder chips and states blank.
//
// The paint canvas does not own its DC (walk marks it doNotDispose), so
// Dispose here only closes and deletes the measuring metafile.
func releasingMeasure(paint walk.PaintFunc) walk.PaintFunc {
	return func(canvas *walk.Canvas, bounds walk.Rectangle) error {
		defer canvas.Dispose()
		return paint(canvas, bounds)
	}
}
