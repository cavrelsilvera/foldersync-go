package core

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"foldersync/internal/config"
)

func moveEnv(t *testing.T, direction, mode string, permanent bool) *env {
	t.Helper()
	e := newEnv(t)
	e.pair.Direction, e.pair.OneWayMode = direction, mode
	e.pair.MoveSource, e.pair.DeleteSourcePermanently = true, permanent
	if err := e.pair.Normalize(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { moveSourceHook = nil })
	return e
}

// inTrash reports whether a file sits in a .fsync-trash folder under root.
func inTrash(t *testing.T, root, name string) bool {
	t.Helper()
	found := false
	filepath.Walk(filepath.Join(root, trashDir), func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() && fi.Name() == name {
			found = true
		}
		return nil
	})
	return found
}

func hasLog(logs []string, part string) bool {
	for _, l := range logs {
		if strings.Contains(l, part) {
			return true
		}
	}
	return false
}

func TestMoveSourceAfterTransfer(t *testing.T) {
	for _, tc := range []struct {
		name      string
		direction string
		mode      string
		permanent bool
	}{
		{"upload copy", config.DirUpload, config.ModeCopy, false},
		{"upload each version once", config.DirUpload, config.ModeUploadOnce, false},
		{"upload permanent", config.DirUpload, config.ModeCopy, true},
		{"download copy", config.DirDownload, config.ModeCopy, false},
		{"download permanent", config.DirDownload, config.ModeCopy, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := moveEnv(t, tc.direction, tc.mode, tc.permanent)
			upload := tc.direction == config.DirUpload
			src, dst, srcRoot := e.locPath, e.nasPath, e.local
			if !upload {
				src, dst, srcRoot = e.nasPath, e.locPath, e.nasPath("")
			}
			e.write(src("in/a.txt"), "a")
			recorded := false
			moveSourceHook = func(rel string) {
				state, _ := e.db.Load(e.pair.ID)
				_, recorded = state[rel] // the history has the delivery first
			}
			got := e.sync()
			e.want(dst("in/a.txt"), "a")
			if exists(src("in/a.txt")) {
				t.Fatalf("the source stayed after a verified transfer\nlogs: %v", e.logs)
			}
			if !recorded {
				t.Error("the source moved before the sync history recorded the delivery")
			}
			if got.SourcesMoved != 1 || got.DeletedLocal+got.DeletedRemote != 0 {
				t.Fatalf("summary %+v", got)
			}
			if inTrash(t, srcRoot, "a.txt") == tc.permanent {
				t.Fatalf("trash holds the source: %v, permanent %v", !tc.permanent, tc.permanent)
			}
			if !exists(src("in")) {
				t.Error("the source folder was removed")
			}
			what := "Moved source to trash after "
			if tc.permanent {
				what = "Deleted source after "
			}
			if !hasLog(e.logs, what) {
				t.Errorf("no %q line: %v", what, e.logs)
			}
			// The next run deletes nothing on the destination.
			got, err := e.syncErr(true)
			if err != nil || got.DeletedLocal+got.DeletedRemote+got.Uploaded+got.Downloaded != 0 {
				t.Fatalf("next run: %+v, %v", got, err)
			}
			e.want(dst("in/a.txt"), "a")
		})
	}
}

// A file already on the destination is not swept away when the option is
// turned on: only files this run transferred move.
func TestMoveSourceLeavesFilesItDidNotTransfer(t *testing.T) {
	e := newEnv(t)
	e.pair.Direction, e.pair.OneWayMode = config.DirUpload, config.ModeCopy
	if err := e.pair.Normalize(); err != nil {
		t.Fatal(err)
	}
	e.write(e.locPath("old.txt"), "old")
	e.write(e.locPath("skip.tmp"), "temp")
	e.sync()
	e.pair.MoveSource = true
	e.write(e.locPath("new.txt"), "new")
	got := e.sync()
	if got.SourcesMoved != 1 || !exists(e.locPath("old.txt")) || exists(e.locPath("new.txt")) || !exists(e.locPath("skip.tmp")) {
		t.Fatalf("summary %+v; old %v new %v tmp %v", got, exists(e.locPath("old.txt")), exists(e.locPath("new.txt")), exists(e.locPath("skip.tmp")))
	}
}

func TestMoveSourceKeepsTheSourceOnAnyDoubt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		upload bool
		change func(e *env)
		reason string
	}{
		{"source edited after upload", true, func(e *env) { e.write(e.locPath("a.txt"), "edited") }, "the source changed"},
		{"server copy replaced", true, func(e *env) { e.write(e.nasPath("a.txt"), "other") }, "does not match"},
		{"local copy edited after download", false, func(e *env) { e.write(e.locPath("a.txt"), "edited") }, "does not match"},
		{"server source changed", false, func(e *env) { e.write(e.nasPath("a.txt"), "newer") }, "the source changed"},
		{"trash cannot be created", true, func(e *env) {
			os.WriteFile(filepath.Join(e.local, trashDir), []byte("in the way"), 0o644)
		}, "could not be moved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			direction := config.DirDownload
			src := (*env).nasPath
			if tc.upload {
				direction, src = config.DirUpload, (*env).locPath
			}
			e := moveEnv(t, direction, config.ModeCopy, false)
			e.write(src(e, "a.txt"), "a")
			moveSourceHook = func(string) { tc.change(e) }
			got, err := e.syncErr(false)
			if err != nil {
				t.Fatal(err)
			}
			if got.SourcesMoved != 0 || !exists(src(e, "a.txt")) {
				t.Fatalf("the source was removed: %+v", got)
			}
			if !hasLog(e.logs, "kept the source of a.txt") || !hasLog(e.logs, tc.reason) {
				t.Fatalf("logs %v, want %q", e.logs, tc.reason)
			}
		})
	}
}

// A failed upload keeps its source; the retry on the next run moves it.
func TestMoveSourceWaitsForASuccessfulRetry(t *testing.T) {
	e := moveEnv(t, config.DirUpload, config.ModeCopy, false)
	e.write(e.locPath("a.txt"), "a")
	e.failPuts = 1
	got, _ := e.syncErr(false)
	if got.Errors == 0 || !exists(e.locPath("a.txt")) || got.SourcesMoved != 0 {
		t.Fatalf("after a failed upload: %+v, source there %v", got, exists(e.locPath("a.txt")))
	}
	got = e.sync()
	if got.SourcesMoved != 1 || exists(e.locPath("a.txt")) {
		t.Fatalf("after the retry: %+v", got)
	}
	e.want(e.nasPath("a.txt"), "a")
}

// Sources moved after transfer are not deletions: a later run neither stops
// at the mass-delete check nor deletes anything on the destination.
func TestMoveSourceDoesNotTripTheMassDeleteCheck(t *testing.T) {
	e := moveEnv(t, config.DirUpload, config.ModeCopy, false)
	for i := range 12 {
		e.write(e.locPath(fmt.Sprintf("f%02d.txt", i)), "x")
	}
	if got := e.sync(); got.SourcesMoved != 12 {
		t.Fatalf("summary %+v", got)
	}
	got, err := e.syncErr(false)
	if err != nil || got.DeletedRemote != 0 {
		t.Fatalf("next run: %+v, %v", got, err)
	}
	for i := range 12 {
		e.want(e.nasPath(fmt.Sprintf("f%02d.txt", i)), "x")
	}
}

func TestMoveSourceOnlyForOneWayCopy(t *testing.T) {
	for _, c := range []struct {
		direction, mode string
		ok              bool
	}{
		{config.DirUpload, config.ModeCopy, true},
		{config.DirUpload, config.ModeUploadOnce, true},
		{config.DirDownload, config.ModeCopy, true},
		{config.DirUpload, config.ModeMirror, false},
		{config.DirDownload, config.ModeMirror, false},
		{config.DirTwoWay, "", false},
	} {
		p := config.Pair{Local: os.TempDir(), Remote: "/x", Direction: c.direction, OneWayMode: c.mode, MoveSource: true}
		if err := p.Normalize(); (err == nil) != c.ok {
			t.Errorf("%s %s: %v", c.direction, c.mode, err)
		}
	}
}
