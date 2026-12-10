//go:build uishots

package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

// Captures the four tabs of the pair editor over a realistic folder tree.
func TestCapturePairEditor(t *testing.T) {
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
	settings.Update(func(c *config.Config) error {
		c.Connections = append(c.Connections, config.Connection{ID: "nas", Name: "Home NAS", Protocol: config.ProtocolSFTP,
			SFTP: config.SFTPServer{Address: "nas.local:22", Username: "me"}})
		return nil
	})
	app, err := core.Open(settingsDir, time.Second)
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

	local := filepath.Join(t.TempDir(), "Work")
	files := map[string]int64{
		"Projects/Clients/Acme/plans.pdf":    48 << 20,
		"Projects/Clients/Globex/model.dwg":  310 << 20,
		"Projects/Archive/2022/backup.zip":   22 << 30,
		"Projects/Archive/2023/backup.zip":   31 << 30,
		"Projects/Templates/letter.docx":     2 << 20,
		"Projects/web/node_modules/pkg/a.js": 90 << 20,
		"Photos/2024/IMG_0001.jpg":           14 << 30,
		"Videos/raw/clip.mov":                212 << 30,
		"Music/album/track01.flac":           38 << 30,
		"Documents/taxes/2024.pdf":           1 << 20,
		"@eaDir/thumbs.db":                   1 << 20,
	}
	for rel, size := range files {
		path := filepath.Join(local, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(path), 0o755)
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		// Sparse first, so the sizes cost no disk space.
		var n uint32
		if err := windows.DeviceIoControl(windows.Handle(f.Fd()), windows.FSCTL_SET_SPARSE, nil, 0, nil, 0, &n, nil); err != nil {
			f.Close()
			t.Fatal(err)
		}
		f.Truncate(size)
		f.Close()
	}
	pair := config.Pair{ID: "p1", Name: "Work to NAS", Local: local, Remote: "/volume1/backup/Work", Transport: config.ProtocolSFTP,
		ConnectionID: "nas", Direction: config.DirUpload, OneWayMode: config.ModeCopy, MoveSource: true, TrashDays: 7,
		Ignore: []string{"node_modules"}, ExcludeFolders: []string{"Projects/Archive/2022", "Videos"}}
	d.window.Starting().Attach(func() {
		time.AfterFunc(400*time.Millisecond, func() {
			d.window.Synchronize(func() {
				p := &pairEditor{owner: d, original: pair}
				if err := p.create(); err != nil {
					t.Error(err)
					d.window.Close()
					return
				}
				p.dialog.Show()
				win.SetWindowPos(p.dialog.Handle(), win.HWND_TOPMOST, 0, 0, 0, 0, win.SWP_NOMOVE|win.SWP_NOSIZE)
				shot := func(name string, wait time.Duration, next func()) {
					time.AfterFunc(wait, func() {
						d.window.Synchronize(func() {
							if err := captureWindow(p.dialog.Handle(), filepath.Join(dir, name)); err != nil {
								t.Error(err)
							}
							next()
						})
					})
				}
				open := func(rel string) {
					if n := findNode(p.tree.roots, rel); n != nil && !n.open {
						p.tree.toggleOpen(n)
					}
				}
				time.AfterFunc(700*time.Millisecond, func() {
					d.window.Synchronize(func() { open("Projects") })
					time.AfterFunc(500*time.Millisecond, func() {
						d.window.Synchronize(func() { open("Projects/Archive"); open("Projects/web") })
					})
				})
				shot("1-folders.png", 2500*time.Millisecond, func() {
					p.tabs.SetCurrentIndex(1)
					shot("2-sync-rules-move.png", 600*time.Millisecond, func() {
						p.tabs.SetCurrentIndex(2)
						p.tryName.SetText("Projects/Archive/2022/backup.zip")
						shot("3-filters.png", 600*time.Millisecond, func() {
							p.tabs.SetCurrentIndex(3)
							shot("4-transfers.png", 600*time.Millisecond, func() {
								p.tabs.SetCurrentIndex(0)
								p.subfolders.SetChecked(false)
								shot("5-folders-subfolders-off.png", 600*time.Millisecond, func() {
									p.dialog.Dispose()
									d.window.Close()
								})
							})
						})
					})
				})
			})
		})
	})
	d.window.Run()
}
