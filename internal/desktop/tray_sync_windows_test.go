package desktop

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lxn/win"
	"golang.org/x/net/webdav"
	"golang.org/x/sys/windows"

	"foldersync/internal/config"
	"foldersync/internal/core"
	"foldersync/internal/dav"
)

// The window hidden in the notification area must keep syncing: local
// changes start a run and the server check interval keeps running.
func TestSyncContinuesWhileHiddenInTheNotificationArea(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if win.FindWindow(syscall.StringToUTF16Ptr("Shell_TrayWnd"), nil) == 0 {
		t.Skip("this desktop has no Windows notification area")
	}

	served := t.TempDir()
	handler := &webdav.Handler{FileSystem: webdav.Dir(served), LockSystem: webdav.NewMemLS()}
	nas := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "user" || p != "pass" {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer nas.Close()

	app, err := core.Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	password := "pass"
	id, err := app.SaveWebDAV(core.ServerInput{Name: "test", URL: nas.URL, Username: "user", Password: &password,
		Pinned: dav.Fingerprint(nas.Certificate())})
	if err != nil {
		t.Fatal(err)
	}
	local := t.TempDir()
	// The longest interval, so only the folder monitor can start the first runs.
	pair, err := app.SavePair(config.Pair{Name: "tray", Local: local, Remote: "/", ConnectionID: id,
		Direction: config.DirTwoWay, AutoSync: true, MonitorLocal: true, CheckSeconds: config.MaxCheckSeconds})
	if err != nil {
		t.Fatal(err)
	}

	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	defer d.monitor.stop()
	icon, tray, err := d.startTray()
	if err != nil {
		t.Fatal(err)
	}
	defer icon.Dispose()
	handle := d.window.Handle()
	callback := windows.NewCallback(func(hwnd uintptr, _ uint32, _ uintptr, _ uint32) uintptr {
		if uintptr(d.window.Handle()) == hwnd {
			d.tick()
		}
		return 0
	})
	if win.SetTimer(handle, 1, 1000, callback) == 0 {
		t.Fatal("could not start the status timer")
	}
	defer win.KillTimer(handle, 1)
	app.StartWithAutomaticSync(2 * time.Second)

	d.window.Show()
	win.ShowWindow(handle, win.SW_MINIMIZE)
	if !tray.hidden || win.IsWindowVisible(handle) {
		t.Fatal("minimizing did not hide the window in the notification area")
	}
	pump := func(what string, done func() bool) {
		t.Helper()
		var msg win.MSG
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); {
			for win.PeekMessage(&msg, 0, 0, 0, win.PM_REMOVE) {
				win.TranslateMessage(&msg)
				win.DispatchMessage(&msg)
			}
			if done() {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("%s did not happen while the window was in the notification area", what)
	}
	exists := func(path string) func() bool {
		return func() bool { _, err := os.Stat(path); return err == nil }
	}
	idle := func() bool {
		st := app.PairViews()[0].Status
		return !st.LastEnd.IsZero() && !st.Running && !st.Queued
	}
	pump("the first automatic run", idle)

	if err := os.WriteFile(filepath.Join(local, "local.txt"), []byte("from the PC"), 0o600); err != nil {
		t.Fatal(err)
	}
	pump("uploading a local change", exists(filepath.Join(served, "local.txt")))
	logged := false
	for _, entry := range app.Logs(0) {
		logged = logged || strings.Contains(entry.Msg, "local changes detected") ||
			strings.Contains(entry.Msg, "checking for changes made during the last sync")
	}
	if !logged {
		t.Fatal("the upload was not started by the folder monitor")
	}

	pair.CheckSeconds = 0 // falls back to the 2 second interval
	if _, err := app.SavePair(pair); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(served, "server.txt"), []byte("from the server"), 0o600); err != nil {
		t.Fatal(err)
	}
	pump("the server check", exists(filepath.Join(local, "server.txt")))
	if !tray.hidden || win.IsWindowVisible(handle) {
		t.Fatal("the window left the notification area during the test")
	}
}
