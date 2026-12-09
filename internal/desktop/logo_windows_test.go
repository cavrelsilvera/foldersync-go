package desktop

import (
	"testing"

	"github.com/lxn/walk"
)

func TestLogoSizeFollowsDPI(t *testing.T) {
	for dpi, want := range map[int]int{96: 40, 120: 50, 144: 60, 168: 60, 192: 80, 240: 100, 288: 120, 384: 120} {
		if got := logoSize(dpi); got != want {
			t.Errorf("logoSize(%d) = %d, want %d", dpi, got, want)
		}
	}
}

func TestLogoImageKeepsCoverageInInk(t *testing.T) {
	ink := walk.RGB(0x10, 0x20, 0x30)
	for _, w := range logoWidths {
		img, err := logoImage(w, ink)
		if err != nil {
			t.Fatal(err)
		}
		if img.Bounds().Dx() != w {
			t.Fatalf("logo-%d is %d wide", w, img.Bounds().Dx())
		}
		var clear, solid bool
		for i := 0; i < len(img.Pix); i += 4 {
			if img.Pix[i] != 0x10 || img.Pix[i+1] != 0x20 || img.Pix[i+2] != 0x30 {
				t.Fatalf("logo-%d pixel %d is not in the ink color", w, i/4)
			}
			clear = clear || img.Pix[i+3] == 0
			solid = solid || img.Pix[i+3] == 255
		}
		if !clear || !solid {
			t.Errorf("logo-%d: transparent %v, opaque %v", w, clear, solid)
		}
	}
}
