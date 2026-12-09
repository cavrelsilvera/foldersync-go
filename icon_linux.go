package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
	"runtime"
)

// drawIcon paints the tray icon: a blue disc with a white sync ring.
func drawIcon(size int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	c := float64(size) / 2
	blue, white := color.NRGBA{0x1f, 0x6f, 0xeb, 0xff}, color.NRGBA{0xff, 0xff, 0xff, 0xff}
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			dx, dy := float64(x)+0.5-c, float64(y)+0.5-c
			d := math.Hypot(dx, dy) / c
			a := math.Atan2(dy, dx)
			switch {
			case d > 0.97:
			case d > 0.42 && d < 0.64 && !(a > -0.5 && a < 0.35) && !(a > 2.64 || a < -2.8):
				img.SetNRGBA(x, y, white)
			default:
				img.SetNRGBA(x, y, blue)
			}
		}
	}
	return img
}

// trayIcon returns the icon in the format the platform's tray wants.
func trayIcon() []byte {
	img := drawIcon(32)
	var buf bytes.Buffer
	if runtime.GOOS != "windows" {
		png.Encode(&buf, img)
		return buf.Bytes()
	}
	// Windows wants an .ico file: header, one directory entry, then a
	// bottom-up 32-bit bitmap followed by an empty transparency mask.
	const n = 32
	pixels := n * n * 4
	mask := n * 4
	le := binary.LittleEndian
	binary.Write(&buf, le, []uint16{0, 1, 1})
	buf.Write([]byte{n, n, 0, 0})
	binary.Write(&buf, le, []uint16{1, 32})
	binary.Write(&buf, le, []uint32{uint32(40 + pixels + mask), 22})
	binary.Write(&buf, le, []uint32{40, n, n * 2})
	binary.Write(&buf, le, []uint16{1, 32})
	binary.Write(&buf, le, []uint32{0, uint32(pixels + mask), 0, 0, 0, 0})
	for y := n - 1; y >= 0; y-- {
		for x := 0; x < n; x++ {
			p := img.NRGBAAt(x, y)
			buf.Write([]byte{p.B, p.G, p.R, p.A})
		}
	}
	buf.Write(make([]byte, mask))
	return buf.Bytes()
}
