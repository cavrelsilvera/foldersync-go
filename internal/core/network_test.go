package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/localfs"
)

// networkApp saves a network folder connection whose "share" is a temp
// folder. No server or network path is involved.
func networkApp(t *testing.T) (*App, string, string) {
	t.Helper()
	app, err := Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	share := filepath.Join(t.TempDir(), "share")
	if err := os.Mkdir(share, 0o755); err != nil {
		t.Fatal(err)
	}
	id, err := app.SaveNetwork(context.Background(), NetworkInput{ConnectionID: NewConnectionID, Name: "NAS share", Path: share})
	if err != nil {
		t.Fatal(err)
	}
	return app, share, id
}

func TestNetworkFolderSync(t *testing.T) {
	app, share, id := networkApp(t)
	local := t.TempDir()
	pair, err := app.SavePair(config.Pair{Name: "Docs", Local: local, Remote: "/docs", Transport: config.ProtocolNetwork,
		ConnectionID: id, Direction: config.DirTwoWay})
	if err != nil {
		t.Fatal(err)
	}
	date := time.Date(2024, 3, 4, 5, 6, 7, 800000000, time.UTC)
	os.WriteFile(filepath.Join(local, "up.txt"), []byte("from this computer"), 0o644)
	os.Chtimes(filepath.Join(local, "up.txt"), date, date)
	os.MkdirAll(filepath.Join(share, "docs", "in"), 0o755)
	os.WriteFile(filepath.Join(share, "docs", "in", "down.txt"), []byte("from the share"), 0o644)

	sum, err := app.runPair(context.Background(), app.Config(), pair, manualSync)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Uploaded != 1 || sum.Downloaded != 1 {
		t.Fatalf("summary = %+v", sum)
	}
	got, err := os.ReadFile(filepath.Join(share, "docs", "up.txt"))
	if err != nil || string(got) != "from this computer" {
		t.Fatalf("uploaded file = %q, %v", got, err)
	}
	fi, _ := os.Stat(filepath.Join(share, "docs", "up.txt"))
	if !fi.ModTime().Equal(date) {
		t.Errorf("uploaded date %v, want %v", fi.ModTime(), date)
	}
	if got, _ := os.ReadFile(filepath.Join(local, "in", "down.txt")); string(got) != "from the share" {
		t.Fatalf("downloaded file = %q", got)
	}
	// A second run finds nothing to do.
	sum, err = app.runPair(context.Background(), app.Config(), pair, manualSync)
	if err != nil || sum.Uploaded+sum.Downloaded != 0 {
		t.Fatalf("second run = %+v, %v", sum, err)
	}
	// Deleting on the share sends the local copy to trash.
	os.Remove(filepath.Join(share, "docs", "in", "down.txt"))
	if _, err := app.runPair(context.Background(), app.Config(), pair, manualSyncWithDeletes); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(local, "in", "down.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Error("a deletion on the share did not reach this computer")
	}
}

// An offline share stops a mirror before anything is deleted.
func TestNetworkFolderOfflineDeletesNothing(t *testing.T) {
	app, share, id := networkApp(t)
	local := t.TempDir()
	pair, err := app.SavePair(config.Pair{Name: "Backup", Local: local, Remote: "/", Transport: config.ProtocolNetwork,
		ConnectionID: id, Direction: config.DirDownload, OneWayMode: config.ModeMirror})
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(share, "keep.txt"), []byte("x"), 0o644)
	if _, err := app.runPair(context.Background(), app.Config(), pair, manualSyncWithDeletes); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(share); err != nil { // the share goes offline
		t.Fatal(err)
	}
	_, err = app.runPair(context.Background(), app.Config(), pair, manualSyncWithDeletes)
	var rootErr *localfs.RootError
	if !errors.As(err, &rootErr) {
		t.Fatalf("sync with the share offline = %v, want RootError", err)
	}
	if !app.serverUnavailable(pair, err) {
		t.Error("an offline share should be retried like a server that is down")
	}
	if got, _ := os.ReadFile(filepath.Join(local, "keep.txt")); string(got) != "x" {
		t.Fatal("the local copy changed while the share was offline")
	}
	if _, err := os.Stat(share); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the sync recreated the offline share folder")
	}
}

func TestNetworkFolderOverlapRefused(t *testing.T) {
	app, share, id := networkApp(t)
	inside := filepath.Join(share, "docs", "mine")
	os.MkdirAll(inside, 0o755)
	cases := map[string]config.Pair{
		"local inside the share folder": {Local: inside, Remote: "/docs"},
		"share folder inside local":     {Local: filepath.Dir(share), Remote: "/docs"},
		"same folder":                   {Local: filepath.Join(share, "docs"), Remote: "/docs"},
	}
	if runtime.GOOS == "windows" {
		cases["same folder, other case"] = config.Pair{Local: strings.ToUpper(filepath.Join(share, "docs")), Remote: "/DOCS"}
	}
	for name, p := range cases {
		p.Name, p.Transport, p.ConnectionID, p.Direction = name, config.ProtocolNetwork, id, config.DirTwoWay
		if _, err := app.SavePair(p); err == nil || !strings.Contains(err.Error(), "overlap") {
			t.Errorf("%s: SavePair = %v, want an overlap error", name, err)
		}
	}
	beside := filepath.Join(filepath.Dir(share), "share-copy")
	os.Mkdir(beside, 0o755)
	if _, err := app.SavePair(config.Pair{Name: "beside", Local: beside, Remote: "/docs", Transport: config.ProtocolNetwork,
		ConnectionID: id, Direction: config.DirTwoWay}); err != nil {
		t.Errorf("a folder beside the share with a similar name was refused: %v", err)
	}
}

func TestNetworkConnectionChecks(t *testing.T) {
	app, _, _ := networkApp(t)
	ctx := context.Background()
	missing := filepath.Join(t.TempDir(), "offline")
	if _, err := app.SaveNetwork(ctx, NetworkInput{ConnectionID: NewConnectionID, Name: "x", Path: missing}); err == nil {
		t.Error("saved a network folder that does not exist")
	}
	if r := app.TestNetwork(ctx, NetworkInput{Path: missing}); r.OK || !strings.Contains(r.Message, "doesn't exist") {
		t.Errorf("test of a missing folder = %+v", r)
	}
	if r := app.TestNetwork(ctx, NetworkInput{Path: "relative"}); r.OK {
		t.Error("a relative path passed the test")
	}
	if r := app.TestNetwork(ctx, NetworkInput{Path: t.TempDir()}); !r.OK {
		t.Errorf("test of a reachable folder = %+v", r)
	}
	if _, ok := findConnection(app.Config(), config.ProtocolNetwork, ""); ok {
		t.Error("network folders have no default connection")
	}
	summaries := app.ConnectionSummaries()
	if s := summaries[len(summaries)-1]; s.Protocol != config.ProtocolNetwork || s.Name != "NAS share" || s.Address == "" {
		t.Errorf("summary = %+v", s)
	}
}

func TestFoldersOverlap(t *testing.T) {
	sep := string(filepath.Separator)
	a := filepath.Join(t.TempDir(), "a")
	for _, c := range []struct {
		x, y string
		want bool
	}{
		{a, a, true},
		{a, a + sep + "b", true},
		{a + sep + "b", a, true},
		{a, a + "b", false},
		{a + sep, a, true},
	} {
		if got := foldersOverlap(c.x, c.y); got != c.want {
			t.Errorf("foldersOverlap(%q, %q) = %v", c.x, c.y, got)
		}
	}
	if runtime.GOOS == "windows" {
		if !foldersOverlap(`\\?\UNC\nas\share\x`, `\\NAS\Share`) || !foldersOverlap(`\\?\C:\data`, `c:\DATA\sub`) {
			t.Error("long-path spellings did not compare equal")
		}
		if foldersOverlap(`\\nas\share`, `\\nas\share2`) {
			t.Error("different shares overlap")
		}
	}
}
