package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

func TestDesktopWindowUsesExistingSettingsAndQueuesManualSync(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	app, err := core.Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	password := "test password"
	if err := app.SetServer(core.ServerInput{URL: "https://nas.example.test:5006", Username: "sync", Password: &password}); err != nil {
		t.Fatal(err)
	}
	id, err := app.SaveWebDAV(core.ServerInput{ConnectionID: core.NewConnectionID, Name: "Second NAS",
		URL: "https://other-nas.example.test:5006", Username: "sync", Password: &password})
	if err != nil {
		t.Fatal(err)
	}
	pair, err := app.SavePair(config.Pair{Name: "Documents", Local: t.TempDir(), Remote: "/test", Direction: config.DirUpload})
	if err != nil {
		t.Fatal(err)
	}

	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	if got := d.connection.url.Text(); got != app.Config().Server.URL {
		t.Fatalf("the native connection form did not load the saved address: %q", got)
	}
	d.connection.selectProfile(id)
	if got := d.connection.url.Text(); got != "https://other-nas.example.test:5006" {
		t.Fatalf("the named connection form loaded the wrong server: %q", got)
	}
	d.connection.selectProfile("")
	if d.connection.password.Text() != "" {
		t.Fatal("the saved password should not appear in the edit field")
	}
	if d.model.RowCount() != 1 {
		t.Fatalf("expected one saved pair in the native table, got %d", d.model.RowCount())
	}
	if selected, ok := d.selected(); !ok || selected.ID != pair.ID {
		t.Fatal("the saved folder pair was not selected")
	}
	card := d.cards.cards[0]
	if got := card.shown.remote; !strings.Contains(got, pair.Remote) {
		t.Fatalf("pair card does not include the server folder: %q", got)
	}
	if !strings.Contains(card.include.ToolTip(), "automatic sync") ||
		!strings.Contains(card.review.ToolTip(), "moves affected files to trash") ||
		!strings.Contains(card.clearNotice.ToolTip(), "Dismiss the local changes notice") {
		t.Fatal("the pair card actions should explain themselves")
	}
	d.toggleIncluded()
	if card.include.Text() != "Include in Sync all" || !strings.Contains(card.include.ToolTip(), "next time") {
		t.Fatal("the inclusion button and its tooltip should describe adding the pair back")
	}
	d.toggleIncluded()

	if st := app.PairViews()[0].Status; st.Queued || st.Running {
		t.Fatal("opening the desktop window requested a sync")
	}
	d.syncSelected(false)
	if !app.PairViews()[0].Status.Queued || d.model.Value(0, 4) != "Queued" {
		t.Fatal("the native Sync selected action did not queue the selected pair")
	}
	d.toggleSyncPaused()
	if !app.SyncPaused() || d.pause.Text() != "Resume all" || d.syncAll.Enabled() || !app.PairViews()[0].Status.Queued {
		t.Fatal("Pause all should hold queued work and disable manual sync")
	}
	d.toggleSyncPaused()
	if app.SyncPaused() || d.pause.Text() != "Pause all" {
		t.Fatal("Resume all should release syncing and restore the Pause all button")
	}

	p := &pairEditor{owner: d}
	if err := p.create(); err != nil {
		t.Fatal(err)
	}
	defer p.dialog.Dispose()
	if err := p.mode.SetCurrentIndex(1); err != nil || !strings.Contains(p.mode.ToolTipText(), "won't resend") {
		t.Fatalf("upload-once option or help did not load: %v", err)
	}
	p.direction.SetCurrentIndex(1)
	if p.mode.CurrentIndex() != 0 || len(p.mode.Model().([]string)) != 3 {
		t.Fatal("changing to Download only should reset the upload-once mode")
	}
	p.direction.SetCurrentIndex(0)
	p.loadConnections(id, config.ProtocolWebDAV)
	if p.selectedConnection() != id {
		t.Fatal("the pair editor did not select the named connection")
	}
	p.name.SetText("Pictures")
	p.local.SetText(t.TempDir())
	p.remote.SetText("/test/pictures")
	if p.monitorLocal.Checked() {
		t.Fatal("monitoring must default to off for a new pair")
	}
	p.monitorLocal.SetChecked(true)
	if p.autoSync.Checked() {
		t.Fatal("automatic sync must default to off for a new pair")
	}
	p.autoSync.SetChecked(true)
	if !p.autoDeletes.Enabled() || p.autoDeletes.Checked() {
		t.Fatal("automatic deletions must be a separate opt-in")
	}
	p.autoDeletes.SetChecked(true)
	p.dialog.Starting().Attach(p.prepareSave)
	p.dialog.FormBase.Run()
	pairs := app.Config().Pairs
	if len(pairs) != 2 || pairs[1].Name != "Pictures" || pairs[1].OneWayMode != config.ModeCopy || pairs[1].ConnectionID != id {
		t.Fatalf("the native pair editor did not save an upload pair in Copy mode: %+v", pairs)
	}

	saved, err := config.Open(app.Dir)
	if err != nil {
		t.Fatal(err)
	}
	pairSettings := saved.Get().Pairs
	if pairSettings[0].MonitorLocal || !pairSettings[1].MonitorLocal {
		t.Fatal("the native editor did not save the monitor choice per pair")
	}
	if pairSettings[0].AutoSync || pairSettings[0].AutoDeletes || !pairSettings[1].AutoSync || !pairSettings[1].AutoDeletes {
		t.Fatal("the native editor did not save the automatic sync choice per pair")
	}

	app.Log("Documents", "info", "test activity entry")
	exported := filepath.Join(t.TempDir(), "activity.log")
	if err := d.activity.writeExport(exported, app.LogFile(), "", "", false); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(exported); err != nil || !strings.Contains(string(data), "test activity entry") {
		t.Fatalf("activity export did not contain the current log entry, error %v", err)
	}
}
