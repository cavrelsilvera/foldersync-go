package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"foldersync/internal/config"
	"foldersync/internal/sshfs"
)

// An archiver that renames its first volume, or a person who renames a
// delivered file, gets a server rename instead of a second upload.
func TestMirrorRenamesTheServerCopyOfARenamedFile(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		e := newEnv(t)
		e.pair.Direction, e.pair.OneWayMode = config.DirUpload, config.ModeMirror
		e.write(e.locPath("set.7z.001"), "first volume")
		e.write(e.locPath("set.7z.002"), "second volume")
		if got := e.sync().Uploaded; got != 2 {
			t.Fatalf("first sync uploaded %d files", got)
		}
		if err := os.Rename(e.locPath("set.7z.001"), e.locPath("set.7z")); err != nil {
			t.Fatal(err)
		}
		mode := manualSync
		if automatic {
			mode = automaticSync
		}
		var logs []string
		got, err := syncPair(context.Background(), e.pair, "PC1", e.c, e.db, mode, func(l, m string) { logs = append(logs, m) })
		if err != nil || got.Errors != 0 || got.Renamed != 1 || got.Uploaded != 0 || got.DeletedRemote != 0 || got.DeletesDeferred {
			t.Fatalf("automatic=%v: rename run %+v, %v, %v", automatic, got, err, logs)
		}
		e.want(e.nasPath("set.7z"), "first volume")
		if exists(e.nasPath("set.7z.001")) {
			t.Fatal("the old name stayed on the server")
		}
		if !strings.Contains(strings.Join(logs, "\n"), "renamed set.7z.001 to set.7z on the server") {
			t.Fatalf("no rename line in the log: %v", logs)
		}
		if got := e.sync(); got.Uploaded+got.DeletedRemote+got.Renamed != 0 {
			t.Fatalf("the run after the rename changed something: %+v", got)
		}
	}
}

func TestTwoWayRenamesTheServerCopyOfARenamedFile(t *testing.T) {
	e := newEnv(t)
	e.write(e.locPath("report.pdf"), "quarterly numbers")
	e.sync()
	if err := os.Rename(e.locPath("report.pdf"), e.locPath("report-final.pdf")); err != nil {
		t.Fatal(err)
	}
	if got := e.sync(); got.Renamed != 1 || got.Uploaded+got.Downloaded+got.DeletedRemote+got.DeletedLocal != 0 {
		t.Fatalf("two-way rename run %+v", got)
	}
	e.want(e.nasPath("report-final.pdf"), "quarterly numbers")
	if exists(e.nasPath("report.pdf")) || exists(e.locPath("report.pdf")) {
		t.Fatal("the old name came back")
	}
}

// Copy keeps destination files, so a renamed file uploads under its new name
// and the delivered copy stays.
func TestCopyUploadsARenamedFileAndKeepsTheOldCopy(t *testing.T) {
	e := newEnv(t)
	e.pair.Direction = config.DirUpload
	e.write(e.locPath("set.7z.001"), "first volume")
	e.sync()
	if err := os.Rename(e.locPath("set.7z.001"), e.locPath("set.7z")); err != nil {
		t.Fatal(err)
	}
	if got := e.sync(); got.Renamed != 0 || got.Uploaded != 1 {
		t.Fatalf("copy rename run %+v", got)
	}
	e.want(e.nasPath("set.7z"), "first volume")
	e.want(e.nasPath("set.7z.001"), "first volume")
}

// A file whose contents changed before the rename, or a match that is not
// unique, uploads instead of renaming a server copy that might differ.
func TestRenameNeedsAnUnchangedUniqueMatch(t *testing.T) {
	t.Run("rewritten before the rename", func(t *testing.T) {
		e := newEnv(t)
		e.pair.Direction, e.pair.OneWayMode = config.DirUpload, config.ModeMirror
		e.write(e.locPath("set.7z.001"), "volume, header not written yet")
		e.sync()
		e.write(e.locPath("set.7z.001"), "volume, header written at the end")
		if err := os.Rename(e.locPath("set.7z.001"), e.locPath("set.7z")); err != nil {
			t.Fatal(err)
		}
		got, err := e.syncErr(true)
		if err != nil || got.Renamed != 0 || got.Uploaded != 1 || got.DeletedRemote != 1 {
			t.Fatalf("rewritten rename run %+v, %v", got, err)
		}
		e.want(e.nasPath("set.7z"), "volume, header written at the end")
	})
	t.Run("two files could be the renamed one", func(t *testing.T) {
		e := newEnv(t)
		e.pair.Direction, e.pair.OneWayMode = config.DirUpload, config.ModeMirror
		e.write(e.locPath("a.bin"), "same bytes")
		e.sync()
		fi, err := os.Stat(e.locPath("a.bin"))
		if err != nil {
			t.Fatal(err)
		}
		e.write(e.locPath("b.bin"), "same bytes")
		if err := os.Chtimes(e.locPath("b.bin"), fi.ModTime(), fi.ModTime()); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(e.locPath("a.bin"), e.locPath("c.bin")); err != nil {
			t.Fatal(err)
		}
		got, err := e.syncErr(true)
		if err != nil || got.Renamed != 0 || got.Uploaded != 2 {
			t.Fatalf("ambiguous rename run %+v, %v", got, err)
		}
	})
	t.Run("server copy changed", func(t *testing.T) {
		e := newEnv(t)
		e.pair.Direction, e.pair.OneWayMode = config.DirUpload, config.ModeMirror
		e.write(e.locPath("a.bin"), "delivered")
		e.sync()
		e.write(e.nasPath("a.bin"), "replaced on the server")
		if err := os.Rename(e.locPath("a.bin"), e.locPath("b.bin")); err != nil {
			t.Fatal(err)
		}
		got, err := e.syncErr(true)
		if err != nil || got.Renamed != 0 || got.Uploaded != 1 {
			t.Fatalf("changed server copy run %+v, %v", got, err)
		}
		e.want(e.nasPath("b.bin"), "delivered")
	})
}

func TestSFTPMirrorRenamesTheServerCopy(t *testing.T) {
	e := newEnv(t)
	address, pin, nas, _ := startTestSFTP(t)
	client, err := sshfs.New(context.Background(), address, "test", "pass", pin)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	pair := config.Pair{ID: "sftp-rename", Direction: config.DirUpload, OneWayMode: config.ModeMirror, Transport: config.ProtocolSFTP, Local: e.local, Remote: "/"}
	e.write(e.locPath("set.7z.001"), "first volume")
	run := func() Summary {
		t.Helper()
		sum, err := syncPair(context.Background(), pair, "PC1", client, e.db, automaticSync, func(_, _ string) {})
		if err != nil || sum.Errors != 0 {
			t.Fatalf("%+v, %v", sum, err)
		}
		return sum
	}
	run()
	if err := os.Rename(e.locPath("set.7z.001"), e.locPath("set.7z")); err != nil {
		t.Fatal(err)
	}
	if got := run(); got.Renamed != 1 || got.Uploaded != 0 {
		t.Fatalf("SFTP rename run %+v", got)
	}
	if b, err := os.ReadFile(filepath.Join(nas, "set.7z")); err != nil || string(b) != "first volume" || exists(filepath.Join(nas, "set.7z.001")) {
		t.Fatalf("server after the rename: %q, %v", b, err)
	}
}
