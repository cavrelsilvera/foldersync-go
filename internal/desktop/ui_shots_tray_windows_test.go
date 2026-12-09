//go:build uishots

package desktop

import (
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"
)

var (
	sheetLight = color.NRGBA{0xee, 0xee, 0xee, 0xff} // Windows 11 light taskbar
	sheetDark  = color.NRGBA{0x20, 0x20, 0x20, 0xff} // dark taskbar
)

// paste draws icon at (x, y) scaled by zoom, pixel for pixel.
func paste(dst *image.NRGBA, icon image.Image, x, y, zoom int) {
	b := icon.Bounds()
	for iy := 0; iy < b.Dy(); iy++ {
		for ix := 0; ix < b.Dx(); ix++ {
			c := icon.At(b.Min.X+ix, b.Min.Y+iy)
			r := image.Rect(x+ix*zoom, y+iy*zoom, x+(ix+1)*zoom, y+(iy+1)*zoom)
			draw.Draw(dst, r, &image.Uniform{c}, image.Point{}, draw.Over)
		}
	}
}

func savePNG(t *testing.T, img image.Image, file string) {
	t.Helper()
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

// TestCaptureTrayStates saves a contact sheet of every state at every tray
// size on both taskbars, actual size and enlarged, and a frame strip.
func TestCaptureTrayStates(t *testing.T) {
	dir := os.Getenv("FSYNC_SHOTS")
	if dir == "" {
		t.Skip("FSYNC_SHOTS is not set")
	}
	sizes := []int{16, 20, 24, 32}
	kinds := []trayKind{traySynced, traySyncing, trayAttention, trayError, trayIdle}
	const zoom, pad = 6, 12
	cell := 32*zoom + pad
	rows := len(kinds) * 2
	sheet := image.NewNRGBA(image.Rect(0, 0, len(sizes)*cell+pad+80, rows*cell+pad))
	draw.Draw(sheet, sheet.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
	for ki, kind := range kinds {
		for ti, dark := range []bool{false, true} {
			row := ki*2 + ti
			bg, ink := sheetLight, inkOnLight
			if dark {
				bg, ink = sheetDark, inkOnDark
			}
			draw.Draw(sheet, image.Rect(0, pad+row*cell-pad/2, sheet.Bounds().Dx(), pad+(row+1)*cell-pad/2), &image.Uniform{bg}, image.Point{}, draw.Src)
			for si, size := range sizes {
				icon := drawTrayMark(size, ink, 0, kind)
				paste(sheet, icon, pad+si*cell, pad+row*cell, zoom)
				paste(sheet, icon, len(sizes)*cell+pad+8, pad+row*cell+si*(size+6), 1) // actual size
			}
		}
	}
	savePNG(t, sheet, filepath.Join(dir, "tray-states.png"))

	// The ring turning, 24 px, both taskbars.
	strip := image.NewNRGBA(image.Rect(0, 0, trayFrames*(24*4+8)+8, 2*(24*4+8)+8))
	for ti, dark := range []bool{false, true} {
		bg, ink := sheetLight, inkOnLight
		if dark {
			bg, ink = sheetDark, inkOnDark
		}
		y := 8 + ti*(24*4+8)
		draw.Draw(strip, image.Rect(0, y-4, strip.Bounds().Dx(), y+24*4+4), &image.Uniform{bg}, image.Point{}, draw.Src)
		for f := 0; f < trayFrames; f++ {
			paste(strip, drawTrayMark(24, ink, float64(f)*math.Pi/trayFrames, traySyncing), 8+f*(24*4+8), y, 4)
		}
	}
	savePNG(t, strip, filepath.Join(dir, "tray-animation-frames.png"))

	// Before and after at the tray sizes.
	compare := image.NewNRGBA(image.Rect(0, 0, len(sizes)*cell+pad, 4*cell+pad))
	draw.Draw(compare, compare.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
	for ti, dark := range []bool{false, true} {
		bg, ink, name := sheetLight, inkOnLight, "dark"
		if dark {
			bg, ink, name = sheetDark, inkOnDark, "light"
		}
		for i := 0; i < 2; i++ {
			row := ti*2 + i
			draw.Draw(compare, image.Rect(0, pad+row*cell-pad/2, compare.Bounds().Dx(), pad+(row+1)*cell-pad/2), &image.Uniform{bg}, image.Point{}, draw.Src)
			for si, size := range sizes {
				var icon image.Image
				if i == 0 {
					f, err := os.Open(filepath.Join(os.Getenv("FSYNC_TRAY_BEFORE"), "tray-"+name+"-"+itoa(size)+".png"))
					if err != nil {
						t.Fatal(err)
					}
					icon, err = png.Decode(f)
					f.Close()
					if err != nil {
						t.Fatal(err)
					}
				} else {
					icon = drawTrayMark(size, ink, 0, traySyncing)
				}
				paste(compare, icon, pad+si*cell, pad+row*cell, zoom)
			}
		}
	}
	savePNG(t, compare, filepath.Join(dir, "tray-before-after.png"))
}

func itoa(n int) string {
	return string(rune('0'+n/10)) + string(rune('0'+n%10))
}
