package desktop

import (
	"image"
	"image/color"
	"math"
)

// The tray mark is the sync ring: two arcs, each ending in an arrowhead.
// It is drawn in code so every size lands on whole pixels, and so the
// animation frames are the same mark turned a step at a time.

// trayKind is what the tray icon says about FolderSync as a whole.
type trayKind int

const (
	traySynced    trayKind = iota // green dot
	traySyncing                   // turning ring, no dot
	trayAttention                 // amber "!": server unavailable or approval needed
	trayError                     // red "!": a pair needs attention
	trayIdle                      // grey dot: paused, or no active pair
)

// trayFrames is how many steps the ring takes for half a turn; the mark
// looks the same after half a turn.
const trayFrames = 12

var (
	inkOnLight = color.NRGBA{0x1b, 0x1b, 0x1b, 0xff} // light taskbar
	inkOnDark  = color.NRGBA{0xff, 0xff, 0xff, 0xff} // dark taskbar
)

type badgeColors struct{ fill, rim color.NRGBA }

var trayBadges = map[trayKind]badgeColors{
	traySynced:    {color.NRGBA{0x22, 0xb0, 0x55, 0xff}, color.NRGBA{0x0f, 0x7a, 0x37, 0xff}},
	trayAttention: {color.NRGBA{0xf5, 0xa0, 0x0b, 0xff}, color.NRGBA{0xa8, 0x5a, 0x06, 0xff}},
	trayError:     {color.NRGBA{0xe0, 0x2f, 0x2f, 0xff}, color.NRGBA{0x99, 0x1b, 0x1b, 0xff}},
	trayIdle:      {color.NRGBA{0x9c, 0xa3, 0xaf, 0xff}, color.NRGBA{0x5f, 0x66, 0x70, 0xff}},
}

// trayGeometry sizes the ring for a pixel size: a stroke of whole pixels,
// 2 px at 16, and a radius that puts both stroke edges on pixel lines.
type trayGeometry struct {
	size, center, radius, stroke, head, length float64
}

func ringGeometry(size int) trayGeometry {
	s := float64(size)
	stroke := math.Max(2, math.Round(s/8))
	head := stroke * 1.2 // arrowhead half width
	if size < 20 {
		head = stroke * 1.6 // big enough to read at 16 px
	}
	inner := math.Floor(s/2 - stroke/2 - head + 0.6)
	return trayGeometry{size: s, center: s / 2, radius: inner + stroke/2, stroke: stroke, head: head, length: stroke * 1.7}
}

// drawTrayMark renders the mark at size pixels, turned by phase radians,
// with the badge for kind in the bottom right corner.
func drawTrayMark(size int, ink color.NRGBA, phase float64, kind trayKind) *image.NRGBA {
	g := ringGeometry(size)
	const ss = 4 // samples per pixel side
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	badge, hasBadge := trayBadges[kind]
	diameter := math.Round(g.size * 0.44)
	bc := g.size - diameter/2 // badge center, touching the corner
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var ring, disc, rim, mark float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					px, py := float64(x)+(float64(sx)+0.5)/ss, float64(y)+(float64(sy)+0.5)/ss
					if hasBadge {
						d := math.Hypot(px-bc, py-bc)
						if d <= diameter/2 {
							disc++
							if d > diameter/2-1 {
								rim++
							} else if badgeGlyph(kind, px-bc, py-bc, diameter) {
								mark++
							}
							continue
						}
						if d <= diameter/2+1 {
							continue // a clear gap keeps the dot apart from the ring
						}
					}
					if inRing(g, px, py, phase) || inCenter(g, px, py) {
						ring++
					}
				}
			}
			n := float64(ss * ss)
			c := blend(color.NRGBA{}, ink, ring/n)
			if disc > 0 {
				body := blend(badge.fill, badge.rim, rim/disc)
				body = blend(body, color.NRGBA{0xff, 0xff, 0xff, 0xff}, mark/disc)
				body.A = uint8(math.Round(255 * disc / n))
				c = over(body, c)
			}
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

// inRing reports whether a point is on one of the two arcs or arrowheads.
func inRing(g trayGeometry, x, y, phase float64) bool {
	dx, dy := x-g.center, y-g.center
	d := math.Hypot(dx, dy)
	a := math.Atan2(dy, dx) - phase
	const arc = 135 * math.Pi / 180
	for _, start := range []float64{25 * math.Pi / 180, 205 * math.Pi / 180} {
		if math.Abs(d-g.radius) <= g.stroke/2 && angleWithin(a, start, start+arc) {
			return true
		}
		if inArrowhead(g, dx, dy, start+arc+phase) {
			return true
		}
	}
	return false
}

// inArrowhead tests the triangle at the end of an arc: its base crosses the
// ring at angle end, its tip lies further along the ring.
func inArrowhead(g trayGeometry, dx, dy, end float64) bool {
	cos, sin := math.Cos(end), math.Sin(end)
	// In the arc end's frame: u across the ring (outward), v along it.
	u := dx*cos + dy*sin - g.radius
	v := -dx*sin + dy*cos
	if v < 0 || v > g.length {
		return false
	}
	half := g.head * (1 - v/g.length)
	return math.Abs(u) <= half
}

func angleWithin(a, from, to float64) bool {
	a = math.Mod(a-from, 2*math.Pi)
	if a < 0 {
		a += 2 * math.Pi
	}
	return a <= to-from
}

// badgeGlyph draws "!" in the attention and error dots.
func badgeGlyph(kind trayKind, x, y, diameter float64) bool {
	if kind != trayAttention && kind != trayError {
		return false
	}
	// Whole pixel rows and columns of the dot, counted from its top left.
	d := int(diameter)
	col, row := int(math.Floor(x+diameter/2)), int(math.Floor(y+diameter/2))
	bar := 1 + (d+1)%2 // an odd dot gets a 1 px bar, an even one 2 px
	left := (d - bar) / 2
	if col < left || col >= left+bar {
		return false
	}
	dot := d - 2 - bar
	return row >= max(1, int(math.Round(diameter*0.15))) && row < dot-1 || row >= dot && row < dot+bar
}

func blend(a, b color.NRGBA, t float64) color.NRGBA {
	mix := func(p, q uint8) uint8 { return uint8(math.Round(float64(p)*(1-t) + float64(q)*t)) }
	if a.A == 0 {
		return color.NRGBA{b.R, b.G, b.B, uint8(math.Round(float64(b.A) * t))}
	}
	return color.NRGBA{mix(a.R, b.R), mix(a.G, b.G), mix(a.B, b.B), mix(a.A, b.A)}
}

// over composites top over bottom.
func over(top, bottom color.NRGBA) color.NRGBA {
	ta, ba := float64(top.A)/255, float64(bottom.A)/255
	a := ta + ba*(1-ta)
	if a == 0 {
		return color.NRGBA{}
	}
	ch := func(t, b uint8) uint8 {
		return uint8(math.Round((float64(t)*ta + float64(b)*ba*(1-ta)) / a))
	}
	return color.NRGBA{ch(top.R, bottom.R), ch(top.G, bottom.G), ch(top.B, bottom.B), uint8(math.Round(a * 255))}
}

// inCenter is the square in the middle of the ring, from 20 px up; at 16
// it would close the ring's opening.
func inCenter(g trayGeometry, x, y float64) bool {
	if g.size < 20 {
		return false
	}
	half := math.Round(g.size * 0.095) // half of an even side
	return math.Abs(x-g.center) <= half && math.Abs(y-g.center) <= half
}
