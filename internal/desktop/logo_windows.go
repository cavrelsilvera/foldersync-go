package desktop

import (
	"embed"
	"fmt"
	"image"
	"image/draw"
	"image/png"

	"github.com/lxn/walk"
)

// The rail logo, pre-rendered from B-dissolving-folder at 100% to 300%.
//
//go:embed logo/*.png
var logoFiles embed.FS

// logoWidths are the embedded widths; 40 is the 100% size.
var logoWidths = []int{40, 50, 60, 80, 100, 120}

const logoWidth = 40

// railLogo caches the logo bitmap for one DPI and ink.
type railLogo struct {
	dpi    int
	ink    walk.Color
	bitmap *walk.Bitmap
	size   walk.Size // in pixels
}

// logoSize returns the embedded width closest to the logo at dpi.
func logoSize(dpi int) int {
	want, best := scalePixels(logoWidth, dpi), logoWidths[0]
	for _, w := range logoWidths {
		if abs(w-want) < abs(best-want) {
			best = w
		}
	}
	return best
}

// at returns the logo for dpi in ink, re-rendering when either changed.
func (l *railLogo) at(dpi int, ink walk.Color) *walk.Bitmap {
	if l.bitmap != nil && l.dpi == dpi && l.ink == ink {
		return l.bitmap
	}
	img, err := logoImage(logoSize(dpi), ink)
	if err != nil {
		return l.bitmap
	}
	bitmap, err := walk.NewBitmapFromImageForDPI(img, dpi)
	if err != nil {
		return l.bitmap
	}
	l.dispose()
	l.dpi, l.ink, l.bitmap = dpi, ink, bitmap
	l.size = walk.Size{Width: img.Bounds().Dx(), Height: img.Bounds().Dy()}
	return bitmap
}

func (l *railLogo) dispose() {
	if l.bitmap != nil {
		l.bitmap.Dispose()
		l.bitmap = nil
	}
}

// logoImage decodes one embedded size and paints its coverage in ink,
// so high contrast themes get their own text color.
func logoImage(width int, ink walk.Color) (*image.NRGBA, error) {
	f, err := logoFiles.Open(fmt.Sprintf("logo/logo-%d.png", width))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	src, err := png.Decode(f)
	if err != nil {
		return nil, err
	}
	img := image.NewNRGBA(src.Bounds())
	draw.Draw(img, img.Bounds(), src, src.Bounds().Min, draw.Src)
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2] = ink.R(), ink.G(), ink.B()
	}
	return img, nil
}
