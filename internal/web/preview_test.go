package web

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

// Serves the browser interface over a sample pair for a manual look.
// FSYNC_WEB_PREVIEW=<file> writes the sign-in URL there and serves for five
// minutes.
func TestPreviewPairForm(t *testing.T) {
	out := os.Getenv("FSYNC_WEB_PREVIEW")
	if out == "" {
		t.Skip("FSYNC_WEB_PREVIEW is not set")
	}
	dir := t.TempDir()
	settings, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(t.TempDir(), "Work")
	for _, rel := range []string{"Projects/Clients/Acme", "Projects/Archive/2022", "Projects/Archive/2023", "Projects/web/node_modules", "Photos/2024", "Videos/raw", "Documents", "@eaDir"} {
		os.MkdirAll(filepath.Join(local, filepath.FromSlash(rel)), 0o755)
	}
	settings.Update(func(c *config.Config) error {
		c.Connections = append(c.Connections, config.Connection{ID: "nas", Name: "Home NAS", Protocol: config.ProtocolSFTP,
			SFTP: config.SFTPServer{Address: "nas.local:22", Username: "me"}})
		c.Pairs = append(c.Pairs, config.Pair{ID: "p1", Name: "Work to NAS", Local: local, Remote: "/volume1/backup/Work",
			Transport: config.ProtocolSFTP, ConnectionID: "nas", Direction: config.DirUpload, OneWayMode: config.ModeCopy,
			MoveSource: true, TrashDays: 7, Ignore: []string{"node_modules"}, ExcludeFolders: []string{"Projects/Archive/2022", "Videos"}})
		return nil
	})
	app, err := core.Open(dir, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	srv, err := Start(app)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	os.WriteFile(out, []byte(srv.URL()), 0o600)
	fmt.Println(srv.URL())
	time.Sleep(5 * time.Minute)
}
