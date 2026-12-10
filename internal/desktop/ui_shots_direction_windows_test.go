//go:build uishots

package desktop

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

// Captures one-way and two-way pair cards and the editor's route strip.
func TestCaptureDirectionArrows(t *testing.T) {
	dir := os.Getenv("FSYNC_SHOTS")
	if dir == "" {
		t.Skip("FSYNC_SHOTS is not set")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	settingsDir := t.TempDir()
	settings, err := config.Open(settingsDir)
	if err != nil {
		t.Fatal(err)
	}
	local := t.TempDir()
	settings.Update(func(c *config.Config) error {
		c.Connections = append(c.Connections, config.Connection{ID: "nas", Name: "Home NAS", Protocol: config.ProtocolSFTP,
			SFTP: config.SFTPServer{Address: "nas.local:22", Username: "me"}})
		for _, p := range []struct{ id, name, dir string }{
			{"p1", "upload", config.DirUpload}, {"p2", "Photos two-way", config.DirTwoWay}, {"p3", "Inbox", config.DirDownload}} {
			c.Pairs = append(c.Pairs, config.Pair{ID: p.id, Name: p.name, Local: local, Remote: "/volume1/backup/" + p.name,
				Transport: config.ProtocolSFTP, ConnectionID: "nas", Direction: p.dir, OneWayMode: config.ModeCopy, Paused: true})
		}
		return nil
	})
	app, err := core.Open(settingsDir, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	defer d.monitor.stop()
	d.window.Show()
	d.window.SetBounds(walk.Rectangle{X: 40, Y: 40, Width: 1280, Height: 760})
	later := func(wait time.Duration, run func()) {
		time.AfterFunc(wait, func() { d.window.Synchronize(run) })
	}
	d.window.Starting().Attach(func() {
		win.SetWindowPos(d.window.Handle(), win.HWND_TOPMOST, 0, 0, 0, 0, win.SWP_NOMOVE|win.SWP_NOSIZE)
		d.ready = true
		d.tabs.SetCurrentIndex(folderPairsTab)
		later(800*time.Millisecond, func() {
			if err := printWindow(d.window.Handle(), win.RECT{}, 1, filepath.Join(dir, "1-pair-cards.png")); err != nil {
				t.Error(err)
			}
			crop := win.RECT{Left: 232, Top: 90, Right: 1180, Bottom: 490} // the three cards at 100%
			if err := printWindow(d.window.Handle(), crop, 2, filepath.Join(dir, "2-pair-cards-zoom.png")); err != nil {
				t.Error(err)
			}
			editor := func(i int, name string, next func()) {
				pairs := app.Config().Pairs
				p := &pairEditor{owner: d, original: pairs[i]}
				if err := p.create(); err != nil {
					t.Error(err)
					next()
					return
				}
				p.dialog.Show()
				win.SetWindowPos(p.dialog.Handle(), win.HWND_TOPMOST, 0, 0, 0, 0, win.SWP_NOMOVE|win.SWP_NOSIZE)
				later(700*time.Millisecond, func() {
					var w, c win.RECT
					win.GetWindowRect(p.dialog.Handle(), &w)
					win.GetWindowRect(p.route.Handle(), &c)
					crop := win.RECT{Left: c.Left - w.Left, Top: c.Top - w.Top, Right: c.Right - w.Left, Bottom: c.Bottom - w.Top}
					if err := printWindow(p.dialog.Handle(), crop, 2, filepath.Join(dir, name)); err != nil {
						t.Error(err)
					}
					p.dialog.Dispose()
					next()
				})
			}
			editor(0, "3-route-upload.png", func() {
				editor(1, "4-route-two-way.png", func() {
					editor(2, "5-route-download.png", func() { d.window.Close() })
				})
			})
		})
	})
	d.window.Run()
}

// printWindow renders only the given window, so nothing else on the screen
// ends up in the picture. crop is in window coordinates; scale enlarges it.
func printWindow(hwnd win.HWND, crop win.RECT, scale int, file string) error {
	var r win.RECT
	win.GetWindowRect(hwnd, &r)
	w, h := r.Right-r.Left, r.Bottom-r.Top
	screen := win.GetDC(0)
	defer win.ReleaseDC(0, screen)
	mem := win.CreateCompatibleDC(screen)
	defer win.DeleteDC(mem)
	bmp := win.CreateCompatibleBitmap(screen, w, h)
	defer win.DeleteObject(win.HGDIOBJ(bmp))
	old := win.SelectObject(mem, win.HGDIOBJ(bmp))
	procPrintWindow.Call(uintptr(hwnd), uintptr(mem), 2) // PW_RENDERFULLCONTENT
	win.SelectObject(mem, old)
	var bi win.BITMAPINFO
	bi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bi.BmiHeader))
	bi.BmiHeader.BiWidth, bi.BmiHeader.BiHeight = w, -h
	bi.BmiHeader.BiPlanes, bi.BmiHeader.BiBitCount = 1, 32
	bi.BmiHeader.BiCompression = win.BI_RGB
	pixels := make([]byte, int(w*h*4))
	win.GetDIBits(mem, bmp, 0, uint32(h), &pixels[0], &bi, win.DIB_RGB_COLORS)
	if crop.Right == 0 {
		crop = win.RECT{Right: w, Bottom: h}
	}
	cw, ch := int(crop.Right-crop.Left), int(crop.Bottom-crop.Top)
	img := image.NewRGBA(image.Rect(0, 0, cw*scale, ch*scale))
	for y := range img.Rect.Dy() {
		for x := range img.Rect.Dx() {
			src := 4 * ((int(crop.Top)+y/scale)*int(w) + int(crop.Left) + x/scale)
			dst := img.PixOffset(x, y)
			img.Pix[dst], img.Pix[dst+1], img.Pix[dst+2], img.Pix[dst+3] = pixels[src+2], pixels[src+1], pixels[src], 255
		}
	}
	f, err := os.Create(file)
	if err != nil {
		return err
	}
	defer f.Close()
	return png.Encode(f, img)
}

var procPrintWindow = windows.NewLazySystemDLL("user32.dll").NewProc("PrintWindow")
