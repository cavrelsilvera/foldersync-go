package core

import (
	"errors"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/dav"
)

func neverRan(t *testing.T, app *App, id, route string) {
	t.Helper()
	time.Sleep(400 * time.Millisecond)
	if st := status(app, id); !st.LastStart.IsZero() || st.Running || st.Queued {
		t.Fatalf("%s: disabled pair ran or stayed queued: %+v", route, st)
	}
}

func TestDisabledPairRefusesManualAndSyncAll(t *testing.T) {
	e := newEnv(t)
	app, p := newApp(t, e, func(p *config.Pair) { p.Disabled = true })
	if err := app.SyncNow(p.ID, false); !errors.Is(err, ErrPairDisabled) {
		t.Fatalf("Sync selected: got %v, want ErrPairDisabled", err)
	}
	if err := app.SyncNow(p.ID, true); !errors.Is(err, ErrPairDisabled) {
		t.Fatalf("delete approval: got %v, want ErrPairDisabled", err)
	}
	app.SyncAll()
	neverRan(t, app, p.ID, "Sync all")
	app.SyncLocalChanges(p.ID)
	neverRan(t, app, p.ID, "local change")
}

func TestDisabledPairSkipsAutomaticAndStartupSync(t *testing.T) {
	e := newEnv(t)
	app, err := Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	pw := "pass"
	if err := app.SetServer(ServerInput{URL: e.srv.URL, Username: "user", Password: &pw, Pinned: dav.Fingerprint(e.srv.Certificate())}); err != nil {
		t.Fatal(err)
	}
	p, err := app.SavePair(config.Pair{Name: "T", Local: e.local, Remote: "/data/sync", AutoSync: true, MonitorLocal: true, Disabled: true})
	if err != nil {
		t.Fatal(err)
	}
	app.StartWithAutomaticSync(50 * time.Millisecond)
	t.Cleanup(app.Close)
	neverRan(t, app, p.ID, "startup and automatic check")
	app.SyncLocalChanges(p.ID)
	neverRan(t, app, p.ID, "realtime change")
	// Enabling an automatic pair lets the normal rules run it.
	if err := app.SetDisabled(p.ID, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "automatic run after enabling", 5*time.Second, func() bool { return !status(app, p.ID).LastEnd.IsZero() })
}

func TestDisablingDropsQueuedWorkAndResumeAll(t *testing.T) {
	e := newEnv(t)
	app, p := newApp(t, e, nil)
	app.SetSyncPaused(true)
	if err := app.SyncNow(p.ID, false); err != nil {
		t.Fatal(err)
	}
	if !status(app, p.ID).Queued {
		t.Fatal("paused pair should be queued")
	}
	if err := app.SetDisabled(p.ID, true); err != nil {
		t.Fatal(err)
	}
	if status(app, p.ID).Queued {
		t.Fatal("disabling must drop the queued run")
	}
	app.SetSyncPaused(false)
	neverRan(t, app, p.ID, "Resume all")

	// A request that slipped into the queue is dropped by the worker.
	app.mu.Lock()
	app.trigger[p.ID] = false
	app.st(p.ID).Queued = true
	app.wakeWorker()
	app.mu.Unlock()
	neverRan(t, app, p.ID, "queued work")

	// Enabling a manual pair does not start a run.
	if err := app.SetDisabled(p.ID, false); err != nil {
		t.Fatal(err)
	}
	neverRan(t, app, p.ID, "enable")
	if app.Config().Pairs[0].Disabled {
		t.Fatal("flag not cleared")
	}
	if err := app.SyncNow(p.ID, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "manual run after enabling", 5*time.Second, func() bool { return !status(app, p.ID).LastEnd.IsZero() })
}

func TestSavingPairKeepsDisabledFlag(t *testing.T) {
	e := newEnv(t)
	app, p := newApp(t, e, nil)
	if err := app.SetDisabled(p.ID, true); err != nil {
		t.Fatal(err)
	}
	p = app.Config().Pairs[0]
	p.Name = "Renamed"
	if _, err := app.SavePair(p); err != nil {
		t.Fatal(err)
	}
	if !app.Config().Pairs[0].Disabled {
		t.Fatal("saving the pair cleared Disabled")
	}
}
