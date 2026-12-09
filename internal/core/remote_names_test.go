package core

import (
	"context"
	"path"
	"runtime"
	"testing"
	"time"

	"foldersync/internal/remote"
)

// namesClient lists fixed entries in the root and nothing below it.
type namesClient struct {
	remote.Client
	names []string
}

func (c namesClient) List(_ context.Context, dir string) ([]remote.Entry, error) {
	if dir != "/root" {
		return nil, nil
	}
	out := make([]remote.Entry, 0, len(c.names))
	for _, n := range c.names {
		out = append(out, remote.Entry{Path: path.Join(dir, n), Name: n, Size: 4, ModTime: time.Unix(1700000000, 0)})
	}
	return out, nil
}

func TestSafeRemoteName(t *testing.T) {
	good := []string{"report.txt", "a b", "..x", "x..", ".hidden", "Résumé.docx", "console.txt", "nullable"}
	bad := []string{"", ".", "..", `..\..\evil.cmd`, `sub\file`, "a/b", "/etc", "a\x00b",
		"con.txt", "NUL.tar.gz", "com1", "LPT¹.log", "aux .txt"}
	if runtime.GOOS == "windows" {
		bad = append(bad, "C:", `C:\evil`, "file.txt:stream", "CON", "nul", "COM1", "con.txt")
	}
	for _, n := range good {
		if !SafeRemoteName(n) {
			t.Errorf("SafeRemoteName(%q) = false, want true", n)
		}
	}
	for _, n := range bad {
		if SafeRemoteName(n) {
			t.Errorf("SafeRemoteName(%q) = true, want false", n)
		}
	}
}

// A server can name a file ..\..\something. On Windows that name would
// put the download outside the sync folder, so the scan must skip it.
func TestScanRemoteSkipsNamesThatLeaveTheSyncFolder(t *testing.T) {
	c := namesClient{names: []string{"ok.txt", `..\..\Startup\evil.cmd`, `sub\x.txt`}}
	sc, err := scanRemote(context.Background(), c, "/root", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := sc.items["ok.txt"]; !ok || len(sc.items) != 1 {
		t.Fatalf("items = %v, want only ok.txt", sc.items)
	}
	if len(sc.blocked) != 2 || len(sc.warnings) != 2 {
		t.Fatalf("blocked = %v warnings = %v, want both bad names blocked", sc.blocked, sc.warnings)
	}
}
