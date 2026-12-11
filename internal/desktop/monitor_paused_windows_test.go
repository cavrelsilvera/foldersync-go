package desktop

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

// A pair that monitors its folder must not read as "off" while Pause all
// has stopped the monitor.
func TestMonitorCardSaysPausedUnderPauseAll(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	app, err := core.Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	app.Start()
	defer app.Close()

	watched, err := app.SavePair(config.Pair{Name: "Watched", Local: t.TempDir(), Remote: "/watched", MonitorLocal: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.SavePair(config.Pair{Name: "Unwatched", Local: t.TempDir(), Remote: "/unwatched"}); err != nil {
		t.Fatal(err)
	}

	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	defer d.monitor.stop()

	detail := func(name string) string {
		for i, row := range d.model.rows {
			if row.cells[0] == name {
				return d.cards.cards[i].shown.detail
			}
		}
		t.Fatalf("no card for %s", name)
		return ""
	}

	d.refresh()
	if d.monitor.watches[watched.ID] == nil || strings.Contains(detail("Watched"), "monitor: off") {
		t.Fatalf("the opted-in pair is not monitored: %q", detail("Watched"))
	}
	if !strings.Contains(detail("Unwatched"), "Local folder monitor: off.") {
		t.Fatalf("unexpected card text for a pair without monitoring: %q", detail("Unwatched"))
	}

	app.SetSyncPaused(true)
	d.refresh()
	if !strings.Contains(detail("Watched"), "Local folder monitor: paused by Pause all.") {
		t.Fatalf("card under Pause all: %q", detail("Watched"))
	}
	if !strings.Contains(detail("Unwatched"), "Local folder monitor: off.") {
		t.Fatalf("Pause all changed a pair without monitoring: %q", detail("Unwatched"))
	}

	app.SetSyncPaused(false)
	d.refresh()
	if d.monitor.watches[watched.ID] == nil || strings.Contains(detail("Watched"), "paused") {
		t.Fatalf("Resume all did not restart the monitor: %q", detail("Watched"))
	}
}
