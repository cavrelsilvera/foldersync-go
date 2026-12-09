package web

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"foldersync/internal/core"
)

func TestSessionInterface(t *testing.T) {
	dir := t.TempDir()
	app, err := core.Open(dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	srv, err := Start(app)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	login, err := url.Parse(srv.URL())
	if err != nil {
		t.Fatal(err)
	}
	if login.Hostname() != "127.0.0.1" || login.Port() == "0" {
		t.Fatalf("expected a loopback listener with an assigned port, got %s", login.Host)
	}
	files, err := filepath.Glob(filepath.Join(dir, "ui-token"))
	if err != nil || len(files) != 0 {
		t.Fatal("the app should not write a session token to disk")
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, Timeout: 5 * time.Second}
	origin := login.Scheme + "://" + login.Host
	request := func(method, address string, action bool, want int) {
		t.Helper()
		req, err := http.NewRequest(method, address, nil)
		if err != nil {
			t.Fatal(err)
		}
		if action {
			req.Header.Set("X-FolderSync", "1")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s %s returned %d, want %d", method, req.URL.Path, resp.StatusCode, want)
		}
		if resp.Request.URL.RawQuery != "" {
			t.Error("the browser should be redirected to a URL without the session token")
		}
	}
	request(http.MethodGet, origin+"/api/state", false, http.StatusUnauthorized)
	request(http.MethodGet, srv.URL(), false, http.StatusOK)
	request(http.MethodGet, origin+"/favicon.ico", false, http.StatusOK)
	request(http.MethodGet, origin+"/api/state", false, http.StatusOK)
	request(http.MethodPost, origin+"/api/pairs/sync-all", false, http.StatusForbidden)
	request(http.MethodPost, origin+"/api/pairs/sync-all", true, http.StatusOK)
	request(http.MethodPost, origin+"/api/run/service", true, http.StatusNotFound)
	request(http.MethodPost, origin+"/api/run/startup", true, http.StatusNotFound)
}
