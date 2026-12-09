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

// Captures the pair editor's Filters tab, once filled in and once with a
// bad regular expression that blocks Save.
func TestCapturePairFilters(t *testing.T) {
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
	pair := config.Pair{ID: "p1", Name: "follow-me", Local: t.TempDir(), Remote: "/follow-me/backups", Direction: config.DirUpload,
		Include: []string{"*.pdf", "reports/**/*.xlsx"}, Ignore: []string{"*.tmp", "node_modules", `re:\.bak$`}}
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
				p.tabs.SetCurrentIndex(2)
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
				shot("pair-filters.png", func() {
					p.ignoreBox.SetText("*.tmp\r\nnode_modules\r\nre:(unclosed")
					if p.save.Enabled() {
						t.Error("Save stays enabled with a bad regular expression")
					}
					shot("pair-filters-bad-regex.png", func() {
						p.dialog.Dispose()
						d.window.Close()
					})
				})
			})
		})
	})
	d.window.Run()
}
