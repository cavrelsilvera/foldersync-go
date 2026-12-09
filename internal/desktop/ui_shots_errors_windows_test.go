//go:build uishots

package desktop

import (
	"crypto/x509"
	"crypto/x509/pkix"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/lxn/walk"
	"github.com/lxn/win"

	"foldersync/internal/config"
	"foldersync/internal/core"
	"foldersync/internal/dav"
)

// Captures pair cards and the Activity list after real failed runs.
func TestCaptureErrorScreens(t *testing.T) {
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
	refusing := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	defer refusing.Close()
	password := "sample"
	nas, err := app.SaveWebDAV(core.ServerInput{Name: "NAS", URL: refusing.URL, Username: "sync", Password: &password,
		Pinned: dav.Fingerprint(refusing.Certificate())})
	if err != nil {
		t.Fatal(err)
	}
	offline, err := app.SaveWebDAV(core.ServerInput{ConnectionID: core.NewConnectionID, Name: "Office", URL: "https://127.0.0.1:1", Username: "sync", Password: &password})
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	local := func(name string) string {
		dir := filepath.Join(root, name)
		os.MkdirAll(dir, 0o755)
		return dir
	}
	var ids []string
	for _, p := range []config.Pair{
		{Name: "AI-Chrome", Local: local("Chrome"), Remote: "/follow-me/AI-Chrome", ConnectionID: nas, Direction: config.DirTwoWay},
		{Name: "Office files", Local: local("Office"), Remote: "/team/office", ConnectionID: offline, Direction: config.DirUpload},
	} {
		saved, err := app.SavePair(p)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, saved.ID)
	}
	w := core.Where{Local: root, Host: "dsm.example.com"}
	zscaler := x509.UnknownAuthorityError{Cert: &x509.Certificate{Issuer: pkix.Name{CommonName: "Zscaler Intermediate Root CA"}}}
	app.Log("Photos", "error", core.Describe(zscaler, w).LogLine())
	app.Log("Photos", "error", core.Describe(&os.PathError{Op: "open", Path: filepath.Join(root, "Chrome", "budget.xlsx"),
		Err: syscall.Errno(32)}, w).LogLine())
	app.Log("Backups", "error", core.Describe(&dav.StatusError{Method: "PUT", Path: "/backups/disk.vhdx", Code: 507}, w).LogLine())
	app.Start()
	for _, id := range ids {
		if err := app.SyncNow(id, false); err != nil {
			t.Fatal(err)
		}
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		done := 0
		for _, v := range app.PairViews() {
			if v.Status.LastError != "" && !v.Status.Running {
				done++
			}
		}
		if done == len(ids) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the runs did not fail in time")
		}
	}

	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	d.window.Show()
	d.window.SetBounds(walk.Rectangle{X: 40, Y: 40, Width: 1400, Height: 800})
	shots := []struct {
		name  string
		setup func()
	}{
		{"7-pair-errors", func() { d.tabs.SetCurrentIndex(folderPairsTab); d.refresh() }},
		{"7-activity-errors", func() {
			d.tabs.SetCurrentIndex(activityTab)
			d.activity.refresh(false)
		}},
		{"7-activity-errors-details", func() {
			for i, row := range d.activity.model.rows {
				if row.level == "Error" {
					d.activity.table.SetCurrentIndex(i)
					break
				}
			}
		}},
	}
	var next func(i int)
	next = func(i int) {
		if i == len(shots) {
			d.window.Close()
			return
		}
		shots[i].setup()
		time.AfterFunc(900*time.Millisecond, func() {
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
