//go:build uishots

package desktop

// Captures each tab with sample data for visual review:
//
//	$env:FSYNC_SHOTS = "C:\path\to\folder"; go test -tags uishots -run TestCaptureScreens ./internal/desktop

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

	"foldersync/internal/config"
	"foldersync/internal/core"
)

func TestCaptureScreens(t *testing.T) {
	dir := os.Getenv("FSYNC_SHOTS")
	if dir == "" {
		t.Skip("FSYNC_SHOTS is not set")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	app, err := core.Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	password := "sample"
	if err := app.SetServer(core.ServerInput{URL: "https://nas.example.test:5006", Username: "sync", Password: &password}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	local := func(name string) string {
		dir := filepath.Join(root, name)
		os.MkdirAll(dir, 0o755)
		return dir
	}
	for _, p := range []config.Pair{
		{Name: "Projects", Local: local("Projects"), Remote: "/backup/projects", Direction: config.DirUpload},
		{Name: "Photos", Local: local("Photos"), Remote: "/photos", Direction: config.DirTwoWay},
		{Name: "Shared docs", Local: local("Shared docs"), Remote: "/team/docs", Direction: config.DirDownload, Disabled: true},
	} {
		if _, err := app.SavePair(p); err != nil {
			t.Fatal(err)
		}
	}
	app.Log("Projects", "info", "uploaded reports/q4-summary.pdf")
	app.Log("Photos", "warn", "skipped IMG_0042.HEIC: file is in use")
	app.Log("Shared docs", "error", "connection reset by peer")
	app.Log("Projects", "info", "sync finished: 12 uploaded, 0 downloaded")

	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	d.window.Show()
	d.window.SetBounds(walk.Rectangle{X: 40, Y: 40, Width: 1280, Height: 800})

	now := time.Now()
	const mib = 1 << 20
	upload := func(id uint64, file string, size, bytes int64) core.TransferView {
		return core.TransferView{ID: id, PairID: "p", Pair: "Projects", File: file, LocalRoot: `C:\Users\Sample\Projects`,
			RemoteRoot: "/backup/projects", Upload: true, Size: size, Bytes: bytes, Started: now.Add(-90 * time.Second)}
	}
	busy := []core.TransferView{
		upload(1, "video/render-final.mp4", 300*mib, 212*mib),
		upload(2, "video/render-draft.mp4", 300*mib, 97*mib),
		upload(3, "archive/2026-q4.zip", 300*mib, 18*mib),
		{ID: 4, PairID: "s", Pair: "Shared docs", File: "handbook.pdf", LocalRoot: `C:\Users\Sample\Documents\Shared`,
			RemoteRoot: "/team/docs", Size: 48 * mib, Bytes: 31 * mib, Started: now.Add(-20 * time.Second)},
	}
	rates := map[uint64]int64{1: 11 * mib, 2: 9 * mib, 3: 7 * mib, 4: 5 * mib}

	type shot struct {
		name  string
		setup func()
	}
	shots := []shot{
		{"1-transfers-uploading", func() {
			d.tabs.SetCurrentIndex(transfersTab)
			d.transfers.views, d.transfers.rates = busy, rates
			d.transfers.render(now, rates)
			d.transfers.table.SetCurrentIndex(2)
		}},
		{"1-transfers-recent", func() {
			done := func(v core.TransferView) core.TransferView {
				v.Bytes, v.Finished = v.Size, now
				return v
			}
			failed := upload(7, "archive/locked.pst", 120*mib, 40*mib)
			failed.Finished, failed.Error = now, "the file is in use by another process"
			d.transfers.views = []core.TransferView{done(busy[0]), done(busy[3]), failed, done(busy[1])}
			d.transfers.mode.SetCurrentIndex(1)
			d.transfers.render(now, nil)
			d.transfers.table.SetCurrentIndex(1)
		}},
		{"2-transfers-empty", func() {
			d.transfers.mode.SetCurrentIndex(0)
			d.transfers.views, d.transfers.rates = nil, nil
			d.transfers.render(now, nil)
		}},
		{"3-folder-pairs", func() { d.tabs.SetCurrentIndex(folderPairsTab) }},
		{"3-folder-pairs-inactive-selected", func() { d.cards.selectCard(2) }},
		{"4-connections-sftp-probe", func() {
			d.tabs.SetCurrentIndex(connectionsTab)
			d.webdavChoice.SetChecked(false)
			d.sftpChoice.SetChecked(true)
			d.showProtocol(true)
			d.sftp.address.SetText("files.example.test:22")
			d.sftp.username.SetText("drop")
			d.sftp.fingerprint.SetText("SHA256:16+lE1o08GKFFIR05OxqJDw6TO1ajRwvLEE2jZEIYFM")
			d.sftp.showResume(true)
			d.sftp.message.SetText("SFTP sign-in succeeded. Select Save connection to use it for folder pairs.\r\n\r\n" +
				"Upload resume: Off. This server doesn't allow reopening files (the server answered SSH_FX_PERMISSION_DENIED (3)), " +
				"so an interrupted upload starts again from the beginning.")
		}},
		{"4-connections", func() {
			d.tabs.SetCurrentIndex(connectionsTab)
			d.sftpChoice.SetChecked(false)
			d.webdavChoice.SetChecked(true)
			d.showProtocol(false)
		}},
		{"5-activity", func() { d.tabs.SetCurrentIndex(activityTab) }},
		{"6-settings", func() { d.tabs.SetCurrentIndex(settingsTab) }},
	}
	var next func(i int)
	next = func(i int) {
		if i == len(shots) {
			d.window.Close()
			return
		}
		shots[i].setup()
		time.AfterFunc(700*time.Millisecond, func() {
			d.window.Synchronize(func() {
				if err := captureWindow(d.window.Handle(), filepath.Join(dir, shots[i].name+".png")); err != nil {
					t.Error(err)
				}
				if err := captureZooms(d, dir, shots[i].name); err != nil {
					t.Error(err)
				}
				next(i + 1)
			})
		})
	}
	d.window.Starting().Attach(func() {
		win.SetWindowPos(d.window.Handle(), win.HWND_TOPMOST, 0, 0, 0, 0, win.SWP_NOMOVE|win.SWP_NOSIZE)
		win.SetForegroundWindow(d.window.Handle())
		time.AfterFunc(500*time.Millisecond, func() { d.window.Synchronize(func() { next(0) }) })
	})
	d.window.Run()
}

// captureWindow copies the window's screen area into a PNG file.
func captureWindow(hwnd win.HWND, file string) error {
	var r win.RECT
	win.GetWindowRect(hwnd, &r)
	return captureRect(r, file, 1)
}

// captureRect copies a screen area into a PNG, enlarged by an integer scale.
func captureRect(r win.RECT, file string, scale int) error {
	w, h := r.Right-r.Left, r.Bottom-r.Top
	screen := win.GetDC(0)
	defer win.ReleaseDC(0, screen)
	mem := win.CreateCompatibleDC(screen)
	defer win.DeleteDC(mem)
	bmp := win.CreateCompatibleBitmap(screen, w, h)
	defer win.DeleteObject(win.HGDIOBJ(bmp))
	old := win.SelectObject(mem, win.HGDIOBJ(bmp))
	win.BitBlt(mem, 0, 0, w, h, screen, r.Left, r.Top, win.SRCCOPY)
	win.SelectObject(mem, old)

	var bi win.BITMAPINFO
	bi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bi.BmiHeader))
	bi.BmiHeader.BiWidth, bi.BmiHeader.BiHeight = w, -h
	bi.BmiHeader.BiPlanes, bi.BmiHeader.BiBitCount = 1, 32
	bi.BmiHeader.BiCompression = win.BI_RGB
	pixels := make([]byte, int(w*h*4))
	win.GetDIBits(mem, bmp, 0, uint32(h), &pixels[0], &bi, win.DIB_RGB_COLORS)
	img := image.NewRGBA(image.Rect(0, 0, int(w)*scale, int(h)*scale))
	for y := range img.Rect.Dy() {
		for x := range img.Rect.Dx() {
			src, dst := 4*((y/scale)*int(w)+x/scale), img.PixOffset(x, y)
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

// captureZooms saves 4x close-ups of the bar ends and table progress cells.
func captureZooms(d *desktop, dir, name string) error {
	var regions []struct {
		r    win.RECT
		file string
	}
	add := func(w walk.Window, left, top, width, height int32, file string) {
		var r win.RECT
		win.GetWindowRect(w.Handle(), &r)
		if left < 0 {
			left = r.Right - r.Left + left
		}
		regions = append(regions, struct {
			r    win.RECT
			file string
		}{win.RECT{Left: r.Left + left, Top: r.Top + top, Right: r.Left + left + width, Bottom: r.Top + top + height}, file})
	}
	switch name {
	case "1-transfers-uploading":
		add(d.transfers.overview.control, -160, 0, 160, 20, "zoom-overall-bar-end")
		add(d.transfers.table, 0, 0, 360, 140, "zoom-file-cells")
		add(d.tabs.control, 0, 0, 200, 300, "zoom-rail")
		add(d.transfers.table, -240, 0, 236, 140, "zoom-live-cells")
	case "1-transfers-recent":
		add(d.transfers.table, -240, 0, 236, 140, "zoom-recent-cells")
	}
	for _, region := range regions {
		if err := captureRect(region.r, filepath.Join(dir, region.file+".png"), 4); err != nil {
			return err
		}
	}
	return nil
}

func TestCaptureBrowseDialog(t *testing.T) {
	dir := os.Getenv("FSYNC_SHOTS")
	if dir == "" {
		t.Skip("FSYNC_SHOTS is not set")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	app, err := core.Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	d.window.Show()
	b := remoteBrowser{app: app}
	if err := b.create(d.window, "/photos"); err != nil {
		t.Fatal(err)
	}
	defer b.dialog.Dispose()
	b.current = core.Listing{Path: "/photos", Parent: "/", Dirs: []string{"/photos/2024", "/photos/2025", "/photos/Albums", "/photos/Scans"}}
	rows := []folderRow{{"2024"}, {"2025"}, {"Albums"}, {"Scans"}}
	b.list.SetModel(rows)
	b.list.SetCurrentIndex(1)
	b.showNewFolder(true)
	b.newName.SetText("Trip/2026")
	b.createFolder()
	b.dialog.Starting().Attach(func() {
		win.SetWindowPos(b.dialog.Handle(), win.HWND_TOPMOST, 0, 0, 0, 0, win.SWP_NOMOVE|win.SWP_NOSIZE)
		win.SetForegroundWindow(b.dialog.Handle())
		time.AfterFunc(600*time.Millisecond, func() {
			b.dialog.Synchronize(func() {
				if err := captureWindow(b.dialog.Handle(), filepath.Join(dir, "8-browse-new-folder.png")); err != nil {
					t.Error(err)
				}
				b.dialog.Cancel()
			})
		})
	})
	b.dialog.Run()
}
