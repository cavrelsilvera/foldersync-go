package desktop

import (
	"fmt"
	"image/png"
	"testing"
)

func TestTraySizeFollowsDPI(t *testing.T) {
	for dpi, want := range map[int]int{96: 16, 120: 20, 144: 24, 168: 32, 192: 32, 240: 40, 288: 48, 384: 64, 480: 64} {
		if got := traySize(dpi); got != want {
			t.Errorf("traySize(%d) = %d, want %d", dpi, got, want)
		}
	}
}

func TestTrayIconsExistForEveryLook(t *testing.T) {
	for _, light := range []bool{true, false} {
		for _, size := range traySizes {
			ink := map[bool]string{true: "dark", false: "light"}[light]
			f, err := trayFiles.Open(fmt.Sprintf("tray/tray-%s-%d.png", ink, size))
			if err != nil {
				t.Fatal(err)
			}
			img, err := png.Decode(f)
			f.Close()
			if err != nil || img.Bounds().Dx() != size || img.Bounds().Dy() != size {
				t.Fatalf("tray-%s-%d: %v %v", ink, size, img.Bounds(), err)
			}
		}
		for _, dpi := range []int{96, 120, 144, 192, 288} {
			icon, err := trayIcon(trayLook{dpi: dpi, light: light})
			if err != nil {
				t.Fatal(err)
			}
			icon.Dispose()
		}
	}
}
