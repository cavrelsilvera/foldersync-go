package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"foldersync/internal/config"
)

// noTrash fails when either side has a .fsync-trash folder.
func noTrash(t *testing.T, e *env) {
	t.Helper()
	for _, dir := range []string{filepath.Join(e.local, trashDir), e.nasPath(trashDir)} {
		if _, err := os.Stat(dir); err == nil {
			t.Fatalf("%s exists", dir)
		}
	}
}

func TestDeletePermanentlySkipsTrash(t *testing.T) {
	e := newEnv(t)
	e.pair.DeletePermanently = true
	e.write(e.locPath("a.txt"), "local a")
	e.write(e.nasPath("r.txt"), "remote r")
	e.sync()
	os.Remove(e.locPath("a.txt"))
	os.Remove(e.nasPath("r.txt"))
	s := e.sync()
	if s.DeletedLocal != 1 || s.DeletedRemote != 1 {
		t.Fatalf("delete sync: %+v %v", s, e.logs)
	}
	e.want(e.nasPath("a.txt"), "<missing>")
	e.want(e.locPath("r.txt"), "<missing>")
	noTrash(t, e)
	if !hasLog(e.logs, "deleted server a.txt") || !hasLog(e.logs, "deleted local r.txt") {
		t.Fatalf("logs: %v", e.logs)
	}
	if s = e.sync(); s.Uploaded+s.Downloaded+s.DeletedLocal+s.DeletedRemote != 0 {
		t.Fatalf("must settle: %+v %v", s, e.logs)
	}
}

func TestDeletePermanentlyMirror(t *testing.T) {
	e := newEnv(t)
	e.pair.Direction, e.pair.OneWayMode, e.pair.DeletePermanently = config.DirDownload, config.ModeMirror, true
	e.write(e.nasPath("keep.txt"), "keep")
	e.write(e.locPath("extra.txt"), "extra")
	s := e.sync()
	if s.DeletedLocal != 1 {
		t.Fatalf("%+v %v", s, e.logs)
	}
	e.want(e.locPath("extra.txt"), "<missing>")
	e.want(e.locPath("keep.txt"), "keep")
	noTrash(t, e)
}

func TestDeletePermanentlyConflictLoser(t *testing.T) {
	for strategy, want := range map[string]string{
		config.ConflictRemote: "nas edit!!",
		config.ConflictLocal:  "local edit",
	} {
		e := conflictSetup(t, strategy)
		e.pair.DeletePermanently = true
		e.sync()
		e.want(e.locPath("doc.txt"), want)
		e.want(e.nasPath("doc.txt"), want)
		noTrash(t, e)
	}
}

func TestDeletePermanentlyMovesSourceOut(t *testing.T) {
	e := moveEnv(t, config.DirUpload, config.ModeCopy, false)
	e.pair.DeletePermanently = true
	e.write(e.locPath("a.txt"), "a")
	e.sync()
	e.want(e.nasPath("a.txt"), "a")
	e.want(e.locPath("a.txt"), "<missing>")
	noTrash(t, e)
}

func TestMassDeleteErrorSaysPermanent(t *testing.T) {
	if msg := (&MassDeleteError{Deletes: 6, Tracked: 10, Permanent: true}).Error(); !strings.Contains(msg, "permanently delete 6 of 10 files") {
		t.Fatal(msg)
	}
	if msg := (&MassDeleteError{Deletes: 6, Tracked: 10}).Error(); !strings.Contains(msg, "move 6 of 10 files to trash") {
		t.Fatal(msg)
	}
}
