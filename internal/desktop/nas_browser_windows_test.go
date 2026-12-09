package desktop

import (
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"

	"foldersync/internal/core"
	"foldersync/internal/dav"
)

func TestNASBrowserCanMapKnownShareAfterRootReturnsHTML(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	nas := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PROPFIND" || r.Header.Get("Depth") != "1" {
			http.Error(w, "expected a folder listing request", http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<html><body>Sign in to DSM</body></html>")
		case "/follow-me/":
			w.Header().Set("Content-Type", "application/xml")
			io.WriteString(w, "<multistatus xmlns=\"DAV:\">"+
				"<response><href>/follow-me/</href><propstat><prop><resourcetype><collection/></resourcetype></prop><status>HTTP/1.1 200 OK</status></propstat></response>"+
				"<response><href>/follow-me/My%20Files/</href><propstat><prop><resourcetype><collection/></resourcetype></prop><status>HTTP/1.1 200 OK</status></propstat></response>"+
				"</multistatus>")
		default:
			http.NotFound(w, r)
		}
	}))
	defer nas.Close()

	app, err := core.Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	password := "test password"
	if err := app.SetServer(core.ServerInput{
		URL: nas.URL, Username: "test", Password: &password, Pinned: dav.Fingerprint(nas.Certificate()),
	}); err != nil {
		t.Fatal(err)
	}

	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	browser := remoteBrowser{app: app}
	if err := browser.create(d.window, ""); err != nil {
		t.Fatal(err)
	}
	defer browser.dialog.Dispose()
	handle := browser.dialog.Handle()
	browser.dialog.Starting().Attach(func() { browser.load(browser.address.Text()) })

	deadline := time.Now().Add(6 * time.Second)
	rootChecked := false
	callback := windows.NewCallback(func(_ uintptr, _ uint32, _ uintptr, _ uint32) uintptr {
		if time.Now().After(deadline) {
			t.Error("timed out waiting for the NAS folder browser")
			browser.dialog.Dispose()
			return 0
		}
		if browser.job.active {
			return 0
		}
		if !rootChecked {
			rootChecked = true
			if browser.use.Enabled() || !strings.Contains(browser.message.Text(), "HTTPS WebDAV address") {
				t.Errorf("ordinary HTML must explain the address problem and prevent mapping: %q", browser.message.Text())
			}
			browser.address.SetText("/follow-me")
			browser.load(browser.address.Text())
			return 0
		}
		if !browser.use.Enabled() || len(browser.current.Dirs) != 1 || browser.current.Dirs[0] != "/follow-me/My Files" {
			t.Errorf("expected the share's folder to be available for mapping: %q, %+v", browser.message.Text(), browser.current)
			browser.dialog.Cancel()
			return 0
		}
		browser.list.SetCurrentIndex(0)
		browser.useFolder()
		return 0
	})
	timer := win.SetTimer(handle, 1, 50, callback)
	if timer == 0 {
		t.Fatal("cannot start the test window timer")
	}
	defer win.KillTimer(handle, timer)
	browser.dialog.FormBase.Run()
	if browser.selected != "/follow-me/My Files" {
		t.Errorf("mapped %q instead of the selected NAS folder", browser.selected)
	}
}
