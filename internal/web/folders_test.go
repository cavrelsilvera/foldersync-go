package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

// The pair form's tree: list, untick a folder, see the parent partly synced
// and a file inside left out.
func TestPairFolderEndpoints(t *testing.T) {
	app, err := core.Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	srv, err := Start(app)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 5 * time.Second}
	if _, err := client.Get(srv.URL()); err != nil {
		t.Fatal(err)
	}
	login, _ := url.Parse(srv.URL())
	post := func(path string, in, out any) {
		t.Helper()
		body, _ := json.Marshal(in)
		req, _ := http.NewRequest(http.MethodPost, "http://"+login.Host+path, bytes.NewReader(body))
		req.Header.Set("X-FolderSync", "1")
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s returned %d", path, resp.StatusCode)
		}
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	local := t.TempDir()
	os.MkdirAll(filepath.Join(local, "Photos", "2023"), 0o755)
	os.MkdirAll(filepath.Join(local, "Docs"), 0o755)
	pair := config.Pair{Local: local, Remote: "/x", Direction: config.DirUpload}

	var rows []core.Subfolder
	post("/api/pairs/subfolders", map[string]any{"pair": pair, "rel": ""}, &rows)
	if len(rows) != 2 || rows[0].Name != "Docs" || rows[1].State != core.FolderIncluded {
		t.Fatalf("top level = %+v", rows)
	}
	var list []string
	post("/api/pairs/exclude", map[string]any{"list": []string{}, "rel": "Photos/2023", "exclude": true}, &list)
	if len(list) != 1 || list[0] != "Photos/2023" {
		t.Fatalf("excluded = %v", list)
	}
	pair.ExcludeFolders = list
	post("/api/pairs/folder-states", map[string]any{"pair": pair, "rows": rows}, &rows)
	if rows[1].State != core.FolderPartial {
		t.Fatalf("Photos should be partly synced: %+v", rows[1])
	}
	var why map[string]string
	post("/api/pairs/why", map[string]any{"pair": pair, "name": "Photos/2023/a.jpg"}, &why)
	if why["reason"] != "folder 'Photos/2023' is unticked" {
		t.Fatalf("why = %v", why)
	}
}
