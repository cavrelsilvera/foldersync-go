package desktop

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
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

// A pair without automatic sync whose run hit a server outage keeps
// retrying while the window is hidden in the notification area.
func TestOutageIsRetriedWhileHiddenInTheNotificationArea(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if win.FindWindow(syscall.StringToUTF16Ptr("Shell_TrayWnd"), nil) == 0 {
		t.Skip("this desktop has no Windows notification area")
	}
	defer core.SetRetryTiming([]time.Duration{300 * time.Millisecond, 500 * time.Millisecond}, 50*time.Millisecond)()

	served := t.TempDir()
	var down atomic.Bool
	handler := &webdav.Handler{FileSystem: webdav.Dir(served), LockSystem: webdav.NewMemLS()}
	nas := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			http.Error(w, "starting up", http.StatusServiceUnavailable)
			return
		}
		if u, p, ok := r.BasicAuth(); !ok || u != "user" || p != "pass" {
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
	id, err := app.SaveWebDAV(core.ServerInput{Name: "nas", URL: nas.URL, Username: "user", Password: &password,
		Pinned: dav.Fingerprint(nas.Certificate())})
	if err != nil {
		t.Fatal(err)
	}
	local := t.TempDir()
	pair, err := app.SavePair(config.Pair{Name: "AI-Chrome", Local: local, Remote: "/", ConnectionID: id, Direction: config.DirUpload})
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
	if win.SetTimer(handle, 1, 200, callback) == 0 {
		t.Fatal("could not start the status timer")
	}
	defer win.KillTimer(handle, 1)
	app.Start() // no automatic sync
	d.window.Show()
	win.ShowWindow(handle, win.SW_MINIMIZE)
	if !tray.hidden {
		t.Fatal("minimizing did not hide the window in the notification area")
	}
	pump := func(what string, done func() bool) {
		t.Helper()
		var msg win.MSG
		for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); {
			for win.PeekMessage(&msg, 0, 0, 0, win.PM_REMOVE) {
				win.TranslateMessage(&msg)
				win.DispatchMessage(&msg)
			}
			if done() {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("%s did not happen while the window was in the notification area (card: %+v)", what, d.cards.cards[0].shown)
	}

	if err := os.WriteFile(filepath.Join(local, "report.txt"), []byte("synced after the outage"), 0o600); err != nil {
		t.Fatal(err)
	}
	down.Store(true)
	if err := app.SyncNow(pair.ID, false); err != nil {
		t.Fatal(err)
	}
	card := func() pairCardView { return d.cards.cards[0].shown }
	pump("the server unavailable status", func() bool {
		v := card()
		return v.state == unavailableState && v.retrying && strings.HasPrefix(v.summary, "retrying")
	})
	if v := card(); v.stateInk != warningInk {
		t.Fatalf("server unavailable must show in the warning color, not %v", v.stateInk)
	}

	down.Store(false)
	pump("the upload after the server came back", func() bool {
		_, err := os.Stat(filepath.Join(served, "report.txt"))
		return err == nil && card().state == "Last run finished" && !card().retrying
	})
	if !tray.hidden || win.IsWindowVisible(handle) {
		t.Fatal("the window left the notification area during the test")
	}
}
