package core

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/dav"
)

func TestPauseAllInterruptsAndContinuesSync(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		name := "manual"
		if automatic {
			name = "automatic"
		}
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			handler := e.srv.Config.Handler
			started, canceled := make(chan struct{}), make(chan struct{})
			release := make(chan struct{})
			var puts atomic.Int32
			e.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPut || puts.Add(1) != 1 {
					handler.ServeHTTP(w, r)
					return
				}
				io.Copy(io.Discard, r.Body)
				close(started)
				select {
				case <-r.Context().Done():
					close(canceled)
				case <-release:
				}
			}))
			t.Cleanup(e.srv.Close)
			defer close(release)
			app, pair := automaticTestApp(t, e, e.local)
			e.write(e.locPath("paused.txt"), "complete this upload after resuming")
			if automatic {
				app.StartWithAutomaticSync(time.Hour)
			} else {
				app.Start()
				if err := app.SyncNow(pair.ID, false); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("upload did not start")
			}
			app.SetSyncPaused(true)
			select {
			case <-canceled:
			case <-time.After(5 * time.Second):
				t.Fatal("server did not see the active upload disconnect")
			}
			waitFor(t, "the current run to stop", 5*time.Second, func() bool {
				return !status(app, pair.ID).Running
			})
			if !app.SyncPaused() || puts.Load() != 1 || exists(e.nasPath("paused.txt")) {
				t.Fatal("upload ran while paused")
			}
			if status(app, pair.ID).Queued == automatic {
				t.Fatal("paused manual work should be queued and automatic work should keep its schedule")
			}
			app.SetSyncPaused(false)
			waitFor(t, "the interrupted upload to finish", 5*time.Second, func() bool {
				s := status(app, pair.ID)
				return !s.Running && s.Summary.Uploaded == 1
			})
			e.want(e.nasPath("paused.txt"), "complete this upload after resuming")
		})
	}
}

func automaticTestApp(t *testing.T, e *env, local string) (*App, config.Pair) {
	t.Helper()
	app, err := Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	password := "pass"
	if err := app.SetServer(ServerInput{
		URL: e.srv.URL, Username: "user", Password: &password, Pinned: dav.Fingerprint(e.srv.Certificate()),
	}); err != nil {
		t.Fatal(err)
	}
	pair, err := app.SavePair(config.Pair{Name: "Automatic", Local: local, Remote: "/data/sync", AutoSync: true})
	if err != nil {
		t.Fatal(err)
	}
	return app, pair
}

func TestAutomaticSyncRunsOnStartupBeforeItsFirstTick(t *testing.T) {
	e := newEnv(t)
	app, pair := automaticTestApp(t, e, e.local)
	e.write(e.locPath("startup.txt"), "ready before launch")
	app.StartWithAutomaticSync(time.Hour)
	waitFor(t, "automatic startup upload", 4*time.Second, func() bool {
		s := status(app, pair.ID)
		return !s.Running && s.Automatic && s.Summary.Uploaded == 1
	})
	e.want(e.nasPath("startup.txt"), "ready before launch")
}

func TestLocalChangesStartAutomaticSyncBeforeTheInterval(t *testing.T) {
	e := newEnv(t)
	app, pair := automaticTestApp(t, e, e.local)
	manual, err := app.SavePair(config.Pair{Name: "Manual", Local: t.TempDir(), Remote: "/data/manual"})
	if err != nil {
		t.Fatal(err)
	}
	app.StartWithAutomaticSync(time.Hour)
	waitFor(t, "automatic startup sync", 4*time.Second, func() bool {
		s := status(app, pair.ID)
		return !s.Running && s.Automatic && !s.LastEnd.IsZero()
	})
	first := status(app, pair.ID).LastEnd

	e.write(e.locPath("dropped.txt"), "copied in by the user")
	app.SyncLocalChanges(pair.ID)
	app.SyncLocalChanges(manual.ID)
	waitFor(t, "automatic sync of the local change", 4*time.Second, func() bool {
		s := status(app, pair.ID)
		return !s.Running && s.LastEnd.After(first) && s.Automatic && s.Summary.Uploaded == 1
	})
	e.want(e.nasPath("dropped.txt"), "copied in by the user")
	if !status(app, manual.ID).LastStart.IsZero() {
		t.Fatal("a pair without automatic sync ran after a local change")
	}
	second := status(app, pair.ID).LastEnd
	time.Sleep(300 * time.Millisecond)
	if status(app, pair.ID).LastEnd != second {
		t.Fatal("one change request started more than one run")
	}
}

func TestAutomaticSyncMovesFilesBetweenTwoComputers(t *testing.T) {
	e := newEnv(t)
	e.props = true
	remoteComputer := t.TempDir()
	a, aPair := automaticTestApp(t, e, e.local)
	b, bPair := automaticTestApp(t, e, remoteComputer)

	manualFolder := t.TempDir()
	manualPair, err := a.SavePair(config.Pair{
		Name: "Manual", Local: manualFolder, Remote: "/data/manual", Direction: config.DirUpload,
	})
	if err != nil {
		t.Fatal(err)
	}
	e.write(filepath.Join(manualFolder, "manual.txt"), "wait for manual sync")

	// Seed both computers so each has something to upload and something to receive.
	e.write(e.locPath("from-a.txt"), "from computer A")
	e.write(filepath.Join(remoteComputer, "from-b.txt"), "from computer B")
	a.StartWithAutomaticSync(120 * time.Millisecond)
	b.StartWithAutomaticSync(120 * time.Millisecond)
	waitFor(t, "automatic transfers both ways", 8*time.Second, func() bool {
		return e.read(e.locPath("from-b.txt")) == "from computer B" &&
			e.read(filepath.Join(remoteComputer, "from-a.txt")) == "from computer A"
	})

	// An edit made on one computer should reach the other too.
	e.write(e.locPath("from-a.txt"), "updated on computer A")
	waitFor(t, "automatic transfer of an edit", 8*time.Second, func() bool {
		return e.read(filepath.Join(remoteComputer, "from-a.txt")) == "updated on computer A"
	})
	if !status(a, aPair.ID).Automatic || !status(b, bPair.ID).Automatic {
		t.Fatal("the completed transfers were not marked as automatic")
	}
	if !status(a, manualPair.ID).LastStart.IsZero() || exists(filepath.Join(e.nas, "data", "manual", "manual.txt")) {
		t.Fatal("a pair with automatic sync off ran anyway")
	}
}

func TestAutomaticSyncDefersDeletionPropagationToManualSync(t *testing.T) {
	e := newEnv(t)
	e.props = true
	a, pair := automaticTestApp(t, e, e.local)
	e.write(e.locPath("from-local/file.txt"), "NAS copy should survive automatic sync")
	e.write(e.locPath("from-nas/file.txt"), "local copy should survive automatic sync")
	a.StartWithAutomaticSync(400 * time.Millisecond)
	waitFor(t, "first automatic sync", 8*time.Second, func() bool {
		s := status(a, pair.ID)
		return !s.Running && s.Summary.Uploaded == 2
	})
	if err := os.RemoveAll(e.locPath("from-local")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(e.nasPath("from-nas")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "deletions deferred", 8*time.Second, func() bool {
		s := status(a, pair.ID)
		return !s.Running && s.Summary.DeletesDeferred
	})
	if !exists(e.nasPath("from-local/file.txt")) || !exists(e.locPath("from-nas/file.txt")) {
		t.Fatal("automatic sync propagated a deletion")
	}
	before := status(a, pair.ID).LastEnd
	waitFor(t, "another scan with the same pending deletions", 8*time.Second, func() bool {
		return status(a, pair.ID).LastEnd.After(before)
	})
	local, remote := 0, 0
	for _, entry := range a.Logs(0) {
		if strings.Contains(entry.Msg, "detected deletion on this computer: from-local/file.txt") {
			local++
		}
		if strings.Contains(entry.Msg, "detected deletion on the server: from-nas/file.txt") {
			remote++
		}
	}
	if local != 1 || remote != 1 {
		t.Fatalf("want one log entry per deletion, got local=%d NAS=%d", local, remote)
	}
	s := runOnce(t, a, pair.ID)
	if s.Automatic || s.Summary.DeletesDeferred || s.Summary.DeletedLocal != 1 || s.Summary.DeletedRemote != 1 {
		t.Fatalf("manual sync did not apply both pending deletions: %+v", s)
	}
	if exists(e.nasPath("from-local")) || exists(e.locPath("from-nas")) {
		t.Fatal("manual sync did not remove the emptied folders")
	}
}

func TestAutomaticSyncMovesOrdinaryDeletionsToTrash(t *testing.T) {
	e := newEnv(t)
	e.props = true
	a, pair := automaticTestApp(t, e, e.local)
	pair.AutoDeletes = true
	if _, err := a.SavePair(pair); err != nil {
		t.Fatal(err)
	}
	e.write(e.locPath("local-removal.txt"), "recover this NAS copy")
	e.write(e.locPath("nas-removal.txt"), "recover this local copy")
	e.write(e.locPath("keep.txt"), "leave this file in place")
	a.StartWithAutomaticSync(400 * time.Millisecond)
	waitFor(t, "initial automatic upload", 8*time.Second, func() bool {
		s := status(a, pair.ID)
		return !s.Running && s.Summary.Uploaded == 3
	})
	if err := os.Remove(e.locPath("local-removal.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(e.nasPath("nas-removal.txt")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "automatic recovery copies", 8*time.Second, func() bool {
		s := status(a, pair.ID)
		return !s.Running && s.Summary.DeletedLocal == 1 && s.Summary.DeletedRemote == 1
	})
	for _, p := range []string{e.locPath("nas-removal.txt"), e.nasPath("local-removal.txt")} {
		if exists(p) {
			t.Fatalf("deleted file is still in the live folder: %s", p)
		}
	}
	if got := glob(t, e.locPath(trashDir+"/*/nas-removal.txt")); len(got) != 1 || e.read(got[0]) != "recover this local copy" {
		t.Fatalf("local recovery copy missing: %v", got)
	}
	if got := glob(t, e.nasPath(trashDir+"/*/local-removal.txt")); len(got) != 1 || e.read(got[0]) != "recover this NAS copy" {
		t.Fatalf("NAS recovery copy missing: %v", got)
	}
	e.want(e.locPath("keep.txt"), "leave this file in place")
	e.want(e.nasPath("keep.txt"), "leave this file in place")
}

func TestAutomaticDeletionsStopBeforeClearingAFolderPair(t *testing.T) {
	e := newEnv(t)
	e.props = true
	e.write(e.locPath("last-file.txt"), "keep until reviewed")
	e.sync()
	if err := os.Remove(e.locPath("last-file.txt")); err != nil {
		t.Fatal(err)
	}
	_, err := syncPair(context.Background(), e.pair, "PC1", e.c, e.db, automaticSyncWithDeletes, func(_, _ string) {})
	var stopped *MassDeleteError
	if !errors.As(err, &stopped) {
		t.Fatalf("would clear a whole side without prompting: %v", err)
	}
	e.want(e.nasPath("last-file.txt"), "keep until reviewed")
}

func TestShorterCheckIntervalIsRecheckedSooner(t *testing.T) {
	app, err := Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	now := time.Now()
	fast := config.Pair{ID: "fast", AutoSync: true, CheckSeconds: 15}
	slow := config.Pair{ID: "slow", AutoSync: true}
	app.st("fast").LastEnd = now.Add(-20 * time.Second)
	app.st("slow").LastEnd = now.Add(-30 * time.Second)
	if pick := app.pickAutomatic([]config.Pair{slow, fast}, now, time.Minute); pick == nil || pick.ID != "fast" {
		t.Fatalf("picked %+v, want the 15 second pair", pick)
	}
	app.st("fast").LastEnd = now.Add(-5 * time.Second)
	if pick := app.pickAutomatic([]config.Pair{slow, fast}, now, time.Minute); pick != nil {
		t.Fatalf("picked %s before its interval passed", pick.ID)
	}
	app.st("slow").LastEnd = now.Add(-61 * time.Second)
	if pick := app.pickAutomatic([]config.Pair{slow, fast}, now, time.Minute); pick == nil || pick.ID != "slow" {
		t.Fatalf("the default 60 second pair was not due after a minute: %+v", pick)
	}
}
