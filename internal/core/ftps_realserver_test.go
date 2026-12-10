package core

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/dav"
	"foldersync/internal/ftps"
	"foldersync/internal/store"
)

// TestFTPSRealServer syncs through a real FTPS server. It is skipped unless
// FTPS_TEST=host:port,user,password[,sha256pin] is set; it works in a new
// folder below the account's root and removes it afterwards.
func TestFTPSRealServer(t *testing.T) {
	raw := os.Getenv("FTPS_TEST")
	if raw == "" {
		t.Skip("set FTPS_TEST to run against an FTPS server")
	}
	f := strings.Split(raw, ",")
	o := ftps.Options{Address: f[0], User: f[1], Password: f[2]}
	if len(f) > 3 {
		o.TLS = dav.TLSOptions{Pin: f[3]}
	}
	ctx := context.Background()
	c, err := ftps.New(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	b := make([]byte, 4)
	rand.Read(b)
	remoteDir := fmt.Sprintf("/fsync-engine-%x", b)
	defer removeFTPTree(c, remoteDir)

	type machine struct {
		local string
		db    *store.DB
		pair  config.Pair
	}
	newMachine := func(direction string) *machine {
		m := &machine{local: t.TempDir()}
		db, err := store.Open(filepath.Join(t.TempDir(), "state.db"), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		m.db = db
		m.pair = config.Pair{ID: "p1", Local: m.local, Remote: remoteDir, Transport: config.ProtocolFTP, Direction: direction, UploadFiles: 4, DownloadFiles: 4}
		if err := m.pair.Normalize(); err != nil {
			t.Fatal(err)
		}
		return m
	}
	run := func(m *machine) Summary {
		t.Helper()
		var logs []string
		s, err := syncPair(ctx, m.pair, "PC1", c, m.db, manualSyncWithDeletes, func(l, msg string) { logs = append(logs, l+": "+msg) })
		if err != nil || s.Errors != 0 {
			t.Fatalf("sync: %v %+v %v", err, s, logs)
		}
		for _, line := range logs {
			if strings.HasPrefix(line, "warn") && !strings.Contains(line, "MFMT") {
				t.Errorf("warning: %s", line)
			}
		}
		return s
	}
	old := time.Date(2020, 5, 6, 7, 8, 9, 0, time.Local)
	write := func(m *machine, rel string, data []byte) {
		p := filepath.Join(m.local, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		os.Chtimes(p, old, old)
	}
	big := make([]byte, 5<<20+3)
	rand.Read(big)

	a := newMachine(config.DirTwoWay)
	write(a, "a.txt", []byte("hello"))
	write(a, "sub/deep/b #1.bin", big)
	write(a, "empty.dat", nil)
	if s := run(a); s.Uploaded != 3 {
		t.Fatalf("first run %+v", s)
	}
	if s := run(a); s.Uploaded+s.Downloaded != 0 {
		t.Fatalf("second run must transfer nothing: %+v", s)
	}

	bm := newMachine(config.DirTwoWay)
	if s := run(bm); s.Downloaded != 3 {
		t.Fatalf("second machine %+v", s)
	}
	got, _ := os.ReadFile(filepath.Join(bm.local, "sub", "deep", "b #1.bin"))
	if !bytes.Equal(got, big) {
		t.Fatal("downloaded content differs")
	}
	if c.Features().SetTime {
		fi, _ := os.Stat(filepath.Join(bm.local, "a.txt"))
		if !fi.ModTime().Equal(old) {
			t.Fatalf("date %v, want %v", fi.ModTime(), old)
		}
	}

	// A change on b reaches a; a deletion on a reaches b.
	write(bm, "a.txt", []byte("changed on b"))
	os.Chtimes(filepath.Join(bm.local, "a.txt"), old.Add(time.Hour), old.Add(time.Hour))
	if s := run(bm); s.Uploaded != 1 {
		t.Fatalf("change run %+v", s)
	}
	if s := run(a); s.Downloaded != 1 {
		t.Fatalf("pull run %+v", s)
	}
	if got, _ := os.ReadFile(filepath.Join(a.local, "a.txt")); string(got) != "changed on b" {
		t.Fatalf("a.txt = %q", got)
	}
	os.Remove(filepath.Join(a.local, "empty.dat"))
	if s := run(a); s.DeletedRemote != 1 {
		t.Fatalf("delete run %+v", s)
	}
	if s := run(bm); s.DeletedLocal != 1 {
		t.Fatalf("delete pull %+v", s)
	}
	entries, err := c.List(ctx, remoteDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name, internalPrefix) && e.Name != ".fsync-trash" {
			t.Errorf("temporary file left on the server: %s", e.Name)
		}
	}
}

func removeFTPTree(c *ftps.Client, dir string) {
	ctx := context.Background()
	entries, _ := c.List(ctx, dir)
	for _, e := range entries {
		if e.IsDir {
			removeFTPTree(c, e.Path)
		} else {
			c.Delete(ctx, e.Path)
		}
	}
	c.Delete(ctx, dir)
}
