package core

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/dav"
	"foldersync/internal/store"
)

// TestRealServer runs the date checks against a real WebDAV server. It is
// skipped unless FSYNC_TEST_URL, FSYNC_TEST_USER, FSYNC_TEST_PASS and
// FSYNC_TEST_PIN (certificate SHA-256) are set. FSYNC_TEST_DIR names an empty
// scratch folder on that server (default /fsync-selftest).
func TestRealServer(t *testing.T) {
	url := os.Getenv("FSYNC_TEST_URL")
	if url == "" {
		t.Skip("no real server configured")
	}
	remote := os.Getenv("FSYNC_TEST_DIR")
	if remote == "" {
		remote = "/fsync-selftest"
	}
	c, err := dav.New(url, os.Getenv("FSYNC_TEST_USER"), os.Getenv("FSYNC_TEST_PASS"), os.Getenv("FSYNC_TEST_PIN"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	remote += "/" + time.Now().Format("20060102-150405")
	defer c.Delete(ctx, remote)
	machine := func() *env {
		e := &env{t: t, local: t.TempDir(), c: c}
		db, err := store.Open(filepath.Join(t.TempDir(), "state.db"), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		e.db = db
		e.pair = config.Pair{ID: "p1", Local: e.local, Remote: remote, FollowLinks: true}
		if err := e.pair.Normalize(); err != nil {
			t.Fatal(err)
		}
		return e
	}
	a := machine()
	seedOld(a)
	before := times(t, a.local)
	if s := a.sync(); s.Uploaded != 4 || s.Downloaded != 0 {
		t.Fatalf("first run: %+v %v", s, a.logs)
	}
	t.Logf("first run log: %v", a.logs)
	sameTimes(t, "after the upload run", before, times(t, a.local))
	for _, wait := range []time.Duration{0, 3 * time.Second} {
		time.Sleep(wait)
		s := a.sync()
		t.Logf("later run: %+v %v", s, a.logs)
		if s.Uploaded+s.Downloaded != 0 {
			t.Fatalf("a later run must transfer nothing: %+v", s)
		}
		sameTimes(t, "after a later run", before, times(t, a.local))
	}
	b := machine()
	if s := b.sync(); s.Downloaded != 4 {
		t.Fatalf("second machine: %+v %v", s, b.logs)
	}
	ta, tb := times(t, a.local), times(t, b.local)
	kept := true
	for _, rel := range []string{"a.txt", "sub/b.bin", "sub/deep/c #1.txt", "empty.dat"} {
		if ta[rel] != tb[rel] {
			kept = false
		}
	}
	t.Logf("original dates reached the second machine: %v", kept)
}
