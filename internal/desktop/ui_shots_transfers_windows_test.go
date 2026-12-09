//go:build uishots

package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/lxn/walk"
	"github.com/lxn/win"

	"foldersync/internal/core"
)

// Captures the Transfers list with running and finished files, then sorted.
func TestCaptureTransfersList(t *testing.T) {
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
	d.window.SetBounds(walk.Rectangle{X: 40, Y: 40, Width: 1280, Height: 820})

	now := time.Now()
	const mib = 1 << 20
	var views []core.TransferView
	rates := map[uint64]int64{}
	for i, part := range []string{"001", "002", "003", "004", "005", "006"} {
		id := uint64(i + 1)
		v := core.TransferView{ID: id, PairID: "p", Pair: "follow-me", File: "backups/DOC_PRT.7z." + part,
			LocalRoot: `C:\Users\Sample\FolderSync\Chrome`, RemoteRoot: "/follow-me/AI-Chrome", Upload: true,
			Size: 1024 * mib, Bytes: int64(100+i*130) * mib, Started: now.Add(-time.Duration(300-i*20) * time.Second)}
		views = append(views, v)
		rates[id] = int64(3+i%4) * mib
	}
	finished := func(id uint64, file string, failed bool) core.TransferView {
		v := core.TransferView{ID: id, PairID: "p", Pair: "follow-me", File: file, LocalRoot: `C:\Users\Sample\FolderSync\Chrome`,
			RemoteRoot: "/follow-me/AI-Chrome", Upload: true, Size: 1024 * mib, Bytes: 1024 * mib,
			Started: now.Add(-20 * time.Minute), Finished: now.Add(-time.Duration(id) * time.Minute)}
		if failed {
			v.Bytes, v.Error = 400*mib, "the connection was lost"
		}
		return v
	}
	views = append(views, finished(20, "backups/DOC_PRT.7z.000", false), finished(19, "archive/DOC_PRT.7z.008", true),
		finished(18, "notes/readme.txt", false))
	shots := []struct {
		name  string
		setup func()
	}{
		{"1-transfers-live", func() {
			d.tabs.SetCurrentIndex(transfersTab)
			d.transfers.views, d.transfers.rates = views, rates
			d.transfers.render(now, rates)
		}},
		{"2-transfers-sorted-by-speed", func() {
			d.transfers.sortBy(transferSpeedColumn)
			d.transfers.sortBy(transferSpeedColumn)
		}},
		{"3-after-clear-completed", d.transfers.clearFinished},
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
