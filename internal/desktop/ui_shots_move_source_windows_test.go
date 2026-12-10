//go:build uishots

package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/lxn/win"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

// Captures the Sync rules tab with Move source on for an upload pair, then
// for a download pair, then unavailable in two-way.
func TestCaptureMoveSource(t *testing.T) {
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
	defer d.monitor.stop()
	local := t.TempDir()
	os.MkdirAll(filepath.Join(local, ".fsync-trash", "20261201-101500"), 0o755)
	os.WriteFile(filepath.Join(local, ".fsync-trash", "20261201-101500", "part.001"), make([]byte, 3<<20), 0o644)
	pair := config.Pair{ID: "p1", Name: "follow-me", Local: local, Remote: "/follow-me/backups", Direction: config.DirUpload,
		MoveSource: true, TrashDays: 7}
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
				p.tabs.SetCurrentIndex(1)
				shot := func(name string, next func()) {
					time.AfterFunc(600*time.Millisecond, func() {
						d.window.Synchronize(func() {
							if err := captureWindow(p.dialog.Handle(), filepath.Join(dir, name)); err != nil {
								t.Error(err)
							}
							next()
						})
					})
				}
				shot("move-source-upload.png", func() {
					p.direction.SetCurrentIndex(1)
					shot("move-source-download.png", func() {
						p.direction.SetCurrentIndex(2)
						if p.moveSource.Enabled() || p.moveSource.Checked() {
							t.Error("two-way still offers Move source")
						}
						shot("move-source-two-way.png", func() {
							p.dialog.Dispose()
							d.window.Close()
						})
					})
				})
			})
		})
	})
	d.window.Run()
}
