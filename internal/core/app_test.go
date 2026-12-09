package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/dav"
)

// newApp starts a full engine against the test NAS of e, with one pair that
// starts only on request.
func newApp(t *testing.T, e *env, tweak func(*config.Pair)) (*App, config.Pair) {
	t.Helper()
	app, err := Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	pw := "pass"
	if err := app.SetServer(ServerInput{URL: e.srv.URL, Username: "user", Password: &pw, Pinned: dav.Fingerprint(e.srv.Certificate())}); err != nil {
		t.Fatal(err)
	}
	p := config.Pair{Name: "T", Local: e.local, Remote: "/data/sync", FollowLinks: true}
	if tweak != nil {
		tweak(&p)
	}
	p, err = app.SavePair(p)
	if err != nil {
		t.Fatal(err)
	}
	app.Start()
	t.Cleanup(app.Close)
	return app, p
}

func status(app *App, id string) PairStatus {
	for _, p := range app.Snapshot().Pairs {
		if p.ID == id {
			return p.Status
		}
	}
	return PairStatus{}
}

func waitFor(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for: %s", what)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestStartupAndLocalChangesDoNotSync(t *testing.T) {
	e := newEnv(t)
	e.write(e.locPath("before.txt"), "before launch")
	app, p := newApp(t, e, nil)
	e.write(e.locPath("after.txt"), "after launch")

	// Let an automatic scheduler or watcher have time to react, if present.
	time.Sleep(2200 * time.Millisecond)
	if st := status(app, p.ID); !st.LastStart.IsZero() || exists(e.nasPath("before.txt")) || exists(e.nasPath("after.txt")) {
		t.Fatalf("sync ran without a request: %+v", st)
	}

	s := runOnce(t, app, p.ID)
	if s.LastError != "" || s.Summary.Uploaded != 2 {
		t.Fatalf("manual sync did not upload both files: %+v", s)
	}
}

func runOnce(t *testing.T, app *App, id string) PairStatus {
	t.Helper()
	before := status(app, id).LastStart
	if err := app.SyncNow(id, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "manual run", 10*time.Second, func() bool { s := status(app, id); return s.LastStart.After(before) && !s.Running })
	return status(app, id)
}

func seed(e *env, n int) {
	for i := 0; i < n; i++ {
		e.write(e.locPath("docs/f"+string(rune('a'+i))+".txt"), "content "+string(rune('a'+i)))
	}
}

func TestEditingAFolderLocationAsksFirst(t *testing.T) {
	e := newEnv(t)
	seed(e, 12)
	app, p := newApp(t, e, nil)
	runOnce(t, app, p.ID)

	moved := p
	moved.Local = filepath.Join(filepath.Dir(e.local), "relocated")
	if _, err := app.SavePair(moved); !errors.Is(err, ErrPathChanged) {
		t.Fatalf("a changed location must not save without a decision: %v", err)
	}
	if got, _ := app.findPair(p.ID); got.Local != p.Local {
		t.Fatal("the pair changed although the save was refused")
	}
	pv, err := app.PreviewChange(context.Background(), moved)
	if err != nil || !pv.LocalChanged || pv.RemoteChanged || pv.Tracked != 12 || !pv.CanMove || !strings.Contains(pv.MoveHow, "Renames the folder") {
		t.Fatalf("preview: %+v %v", pv, err)
	}
	// A target that holds files blocks the move.
	busy := p
	busy.Local = t.TempDir()
	os.WriteFile(filepath.Join(busy.Local, "other.txt"), []byte("x"), 0o644)
	if pv, _ := app.PreviewChange(context.Background(), busy); pv.CanMove || !strings.Contains(pv.MoveBlocked, "already holds files") {
		t.Fatalf("non-empty target: %+v", pv)
	}
	if _, err := app.SavePairWith(context.Background(), busy, ChangeMove); err == nil {
		t.Fatal("a move into a folder with files must be refused")
	}
}

func TestMoveLocalFolderKeepsState(t *testing.T) {
	for _, mode := range []string{"rename", "copy"} {
		e := newEnv(t)
		seed(e, 12)
		os.MkdirAll(e.locPath("empty-dir"), 0o755)
		app, p := newApp(t, e, nil)
		runOnce(t, app, p.ID)
		if mode == "copy" {
			renameTree = func(string, string) error { return syscall.EXDEV } // as if on another drive
			forceCopy = true
		}
		moved := p
		moved.Local = filepath.Join(t.TempDir(), "new-home")
		_, err := app.SavePairWith(context.Background(), moved, ChangeMove)
		renameTree, forceCopy = os.Rename, false
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		if exists(e.local) {
			t.Fatalf("%s: the old folder is still there", mode)
		}
		if got, _ := os.ReadFile(filepath.Join(moved.Local, "docs", "fa.txt")); string(got) != "content a" {
			t.Fatalf("%s: content missing at the new place", mode)
		}
		if !exists(filepath.Join(moved.Local, "empty-dir")) {
			t.Fatalf("%s: empty folder lost", mode)
		}
		s := runOnce(t, app, p.ID)
		if s.LastError != "" || s.Summary.Uploaded+s.Summary.Downloaded+s.Summary.DeletedLocal+s.Summary.DeletedRemote+s.Summary.Conflicts != 0 || s.Summary.Files != 12 {
			t.Fatalf("%s: after the move nothing may transfer: %+v", mode, s)
		}
	}
}

func TestFailedCopyMoveLeavesOriginalUntouched(t *testing.T) {
	e := newEnv(t)
	seed(e, 3)
	if err := os.Symlink(t.TempDir(), e.locPath("a-link")); err != nil {
		t.Skip(err)
	}
	app, p := newApp(t, e, nil)
	runOnce(t, app, p.ID)
	renameTree, forceCopy = func(string, string) error { return syscall.EXDEV }, true
	defer func() { renameTree, forceCopy = os.Rename, false }()
	moved := p
	moved.Local = filepath.Join(t.TempDir(), "new-home")
	_, err := app.SavePairWith(context.Background(), moved, ChangeMove)
	if err == nil || !strings.Contains(err.Error(), "original folder is untouched") {
		t.Fatalf("want a refusal: %v", err)
	}
	if !exists(e.locPath("docs/fa.txt")) || exists(moved.Local) {
		t.Fatal("the original must stay complete and the partial copy must be gone")
	}
	if got, _ := app.findPair(p.ID); got.Local != p.Local {
		t.Fatal("the pair must still point at the original folder")
	}
}

func TestMoveNASFolderKeepsState(t *testing.T) {
	e := newEnv(t)
	seed(e, 12)
	app, p := newApp(t, e, nil)
	runOnce(t, app, p.ID)
	moved := p
	moved.Remote = "/data/renamed/deeper"
	pv, _ := app.PreviewChange(context.Background(), moved)
	if !pv.RemoteChanged || !pv.CanMove || pv.Tracked != 12 {
		t.Fatalf("preview: %+v", pv)
	}
	if _, err := app.SavePairWith(context.Background(), moved, ChangeMove); err != nil {
		t.Fatal(err)
	}
	if exists(e.nasPath("docs/fa.txt")) || !exists(filepath.Join(e.nas, "data", "renamed", "deeper", "docs", "fa.txt")) {
		t.Fatal("the NAS folder did not move")
	}
	s := runOnce(t, app, p.ID)
	if s.LastError != "" || s.Summary.Uploaded+s.Summary.Downloaded+s.Summary.DeletedLocal+s.Summary.DeletedRemote != 0 {
		t.Fatalf("after the NAS move nothing may transfer: %+v", s)
	}
}

func TestRescanLeavesBothLocationsAlone(t *testing.T) {
	e := newEnv(t)
	seed(e, 12)
	app, p := newApp(t, e, nil)
	runOnce(t, app, p.ID)
	other := p
	other.Local = t.TempDir() // empty
	if _, err := app.SavePairWith(context.Background(), other, ChangeRescan); err != nil {
		t.Fatal(err)
	}
	s := runOnce(t, app, p.ID)
	if s.Summary.Downloaded != 12 || s.Summary.DeletedRemote != 0 || s.Summary.DeletedLocal != 0 {
		t.Fatalf("re-scan must copy, never delete: %+v", s)
	}
	if !exists(e.locPath("docs/fa.txt")) || !exists(e.nasPath("docs/fa.txt")) {
		t.Fatal("old local folder and NAS folder must keep their files")
	}
}

// A mirror pair pointed at an empty source has no sync state yet. The safety
// stop must still protect the destination.
func TestMirrorWithoutStateIsStoppedBeforeMassDelete(t *testing.T) {
	e := newEnv(t)
	seed(e, 12)
	app, p := newApp(t, e, func(p *config.Pair) { p.Direction, p.OneWayMode = config.DirUpload, config.ModeMirror })
	runOnce(t, app, p.ID)
	other := p
	other.Local = t.TempDir() // empty source
	if _, err := app.SavePairWith(context.Background(), other, ChangeRescan); err != nil {
		t.Fatal(err)
	}
	if s := runOnce(t, app, p.ID); !s.NeedsConfirm {
		t.Fatalf("expected delete confirmation: %+v", s)
	}
	if !exists(e.nasPath("docs/fa.txt")) {
		t.Fatal("the mirror emptied the NAS folder without asking")
	}
}

// Another machine moved or removed the NAS folder. That must stop the pair,
// not send the local files to trash.
func TestVanishedNASFolderStopsThePair(t *testing.T) {
	e := newEnv(t)
	seed(e, 3) // below the size where the mass-delete stop applies
	app, p := newApp(t, e, nil)
	runOnce(t, app, p.ID)
	os.Rename(e.nasPath(""), e.nasPath("")+"-moved-away")
	s := runOnce(t, app, p.ID)
	if !strings.Contains(s.LastError, "no longer exists") || !exists(e.locPath("docs/fa.txt")) {
		t.Fatalf("want a stop and untouched local files: %+v", s)
	}
}
