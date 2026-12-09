package core

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/sshfs"
)

func TestKeepWebDAVDatesOnSFTPSwitch(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.props = true
	address, fingerprint, _ := startTestSFTPAt(t, e.nas)
	a, pair := newApp(t, e, nil)
	password := "pass"
	if err := a.SetSFTP(ctx, SFTPInput{SFTPServer: config.SFTPServer{Address: address, Username: "test", Fingerprint: fingerprint}, Password: &password}); err != nil {
		t.Fatal(err)
	}
	date := time.Date(2019, 3, 4, 5, 6, 7, 987, time.UTC)
	for _, name := range []string{"saved.txt", "stale.txt", "missing.txt"} {
		e.write(e.locPath(name), name)
		e.write(e.nasPath(name), name)
	}
	for _, name := range []string{"saved.txt", "stale.txt"} {
		p := pair.Remote + "/" + name
		entry, err := e.c.Stat(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.c.SetStamp(ctx, p, stampFor(date.UnixNano(), entry)); err != nil {
			t.Fatal(err)
		}
	}
	e.write(e.nasPath("stale.txt"), "stale.txt") // A newer NAS version of the same size.
	saved, err := os.Stat(e.nasPath("saved.txt"))
	if err != nil {
		t.Fatal(err)
	}
	localBefore := times(t, e.local)
	stale, err := os.Stat(e.nasPath("stale.txt"))
	if err != nil {
		t.Fatal(err)
	}
	missing, err := os.Stat(e.nasPath("missing.txt"))
	if err != nil {
		t.Fatal(err)
	}
	next := pair
	next.Transport = config.ProtocolSFTP
	preview, err := a.PreviewChange(ctx, next)
	if err != nil || !preview.CanKeepWebDAVDates {
		t.Fatalf("WebDAV to SFTP preview %+v: %v", preview, err)
	}
	if _, err := a.SavePairWith(ctx, next, ChangeKeepWebDAVDates); err != nil {
		t.Fatal(err)
	}
	if saved, _ := a.findPair(pair.ID); saved.Protocol() != config.ProtocolSFTP {
		t.Fatal("pair did not switch to SFTP")
	}
	sameTimes(t, "local", localBefore, times(t, e.local))
	for name, expected := range map[string]time.Time{"saved.txt": date.Truncate(time.Second), "stale.txt": stale.ModTime(), "missing.txt": missing.ModTime()} {
		stat, err := os.Stat(e.nasPath(name))
		if err != nil {
			t.Fatal(err)
		}
		if !stat.ModTime().Equal(expected) {
			t.Errorf("%s has date %s, want %s", name, stat.ModTime(), expected)
		}
		if name == "saved.txt" && !os.SameFile(saved, stat) {
			t.Error("the migration replaced the existing file")
		}
		payload, err := os.ReadFile(e.nasPath(name))
		if err != nil || string(payload) != name {
			t.Fatalf("changed payload %s: %q, %v", name, payload, err)
		}
	}
}

func TestMigrateWebDAVDateSkipsDifferentContents(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.props = true
	address, fingerprint, root, _ := startTestSFTP(t)
	target, err := sshfs.New(ctx, address, "test", "pass", fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	const oldPath = "/data/sync/note.txt"
	const newPath = "/note.txt"
	e.write(e.nasPath("note.txt"), "old")
	e.write(filepath.Join(root, "note.txt"), "new")
	source, err := e.c.Stat(ctx, oldPath)
	if err != nil {
		t.Fatal(err)
	}
	source.Stamp = stampFor(time.Unix(1234567890, 0).UnixNano(), source)
	if err := e.c.SetStamp(ctx, oldPath, source.Stamp); err != nil {
		t.Fatal(err)
	}
	before, err := target.Stat(ctx, newPath)
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := migrateWebDAVDate(ctx, e.c, target, oldPath, newPath, ritemOf(source), ritemOf(before)); changed || err != nil {
		t.Fatalf("different contents: changed=%v, error=%v", changed, err)
	}
	after, err := target.Stat(ctx, newPath)
	if err != nil || !after.ModTime.Equal(before.ModTime) {
		t.Fatalf("SFTP date changed for different contents: %v, %v", after.ModTime, err)
	}
}
