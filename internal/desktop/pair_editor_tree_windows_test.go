package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

func treeFixture(t *testing.T) (*core.App, *desktop, string) {
	t.Helper()
	dir := t.TempDir()
	settings, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.Update(func(c *config.Config) error {
		c.SFTP.Address = "nas.example.test:22"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	local := t.TempDir()
	for _, rel := range []string{"Photos/2023", "Photos/2024", "Docs", "build"} {
		if err := os.MkdirAll(filepath.Join(local, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	app, err := core.Open(dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close() })
	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.window.Dispose() })
	return app, d, local
}

// fillTree loads the tree without the message loop the dialog would run.
func fillTree(t *testing.T, p *pairEditor) {
	t.Helper()
	rows, err := core.ListSubfolders(p.editedPair(), "")
	if err != nil {
		t.Fatal(err)
	}
	p.tree.roots = p.tree.nodes(rows, 0)
	p.tree.restate()
	p.tree.refresh()
}

func findNode(nodes []*treeNode, rel string) *treeNode {
	for _, n := range nodes {
		if n.row.Rel == rel {
			return n
		}
		if found := findNode(n.children, rel); found != nil {
			return found
		}
	}
	return nil
}

// Unticking a folder saves it as excluded, its parent shows as partly
// synced, and a new Ignore line marks a folder as left out by pattern.
func TestPairEditorTreeExcludesFolders(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	app, d, local := treeFixture(t)
	p := &pairEditor{owner: d, original: config.Pair{Name: "Archive", Local: local, Remote: "/archive",
		Transport: config.ProtocolSFTP, Direction: config.DirUpload}}
	if err := p.create(); err != nil {
		t.Fatal(err)
	}
	defer p.dialog.Dispose()
	fillTree(t, p)
	photos := findNode(p.tree.roots, "Photos")
	if photos == nil || photos.row.State != core.FolderIncluded {
		t.Fatalf("Photos should load as included: %+v", photos)
	}
	rows, _ := core.ListSubfolders(p.editedPair(), "Photos")
	photos.children, photos.loaded, photos.open = p.tree.nodes(rows, 1), true, true
	p.tree.toggleTick(findNode(p.tree.roots, "Photos/2023"))
	p.tree.restate()
	if photos.row.State != core.FolderPartial || findNode(p.tree.roots, "Photos/2023").row.State != core.FolderExcluded {
		t.Fatal("unticking Photos/2023 should leave Photos partly synced")
	}
	p.ignoreBox.SetText("build")
	p.tabChanged()
	if b := findNode(p.tree.roots, "build"); b.row.State != core.FolderByPattern || p.tree.tickable(b) {
		t.Fatalf("build should be left out by the Ignore pattern: %+v", b.row)
	}
	p.tryName.SetText("Photos/2023/a.jpg")
	if p.tryText != "Left out: folder 'Photos/2023' is unticked" {
		t.Fatalf("try a file name says %q", p.tryText)
	}
	p.tryName.SetText("Docs/a.pdf")
	if !p.trySynced {
		t.Fatalf("Docs/a.pdf should sync: %q", p.tryText)
	}
	p.subfolders.SetChecked(false)
	if p.tree.tickable(findNode(p.tree.roots, "Docs")) {
		t.Fatal("rows should be locked while Include subfolders is off")
	}
	p.subfolders.SetChecked(true)
	p.prepareSave()
	if got := app.Config().Pairs; len(got) != 1 || !slices.Equal(got[0].ExcludeFolders, []string{"Photos/2023"}) {
		t.Fatalf("saved pairs = %+v, message %q", got, p.message.Text())
	}
}

// Move is offered for one-way pairs and saves as the move-source option, so
// older builds read the same fields.
func TestPairEditorMoveMode(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	app, d, local := treeFixture(t)
	saved := config.Pair{Name: "Outbox", Local: local, Remote: "/out", Transport: config.ProtocolSFTP,
		Direction: config.DirUpload, OneWayMode: config.ModeUploadOnce, MoveSource: true, TrashDays: 3}
	p := &pairEditor{owner: d, original: saved}
	if err := p.create(); err != nil {
		t.Fatal(err)
	}
	defer p.dialog.Dispose()
	if p.modeKey() != modeMove || !p.moveOnce.Checked() || !shown(p.movePanel) {
		t.Fatal("a move-source pair should open in Move mode with each-version-once ticked")
	}
	if p.modeHint.Text() != modeTips[modeMove] {
		t.Fatalf("Move description is %q", p.modeHint.Text())
	}
	p.direction.SetCurrentIndex(1)
	if p.modeKey() != modeMove || shown(p.moveOnce) {
		t.Fatal("Download only keeps Move but has no each-version-once choice")
	}
	p.direction.SetCurrentIndex(0)
	p.moveOnce.SetChecked(false)
	p.deleteSource.SetChecked(true)
	p.prepareSave()
	got := app.Config().Pairs
	if len(got) != 1 || !got[0].MoveSource || got[0].OneWayMode != config.ModeCopy || !got[0].DeleteSourcePermanently || got[0].TrashDays != 3 {
		t.Fatalf("saved pairs = %+v, message %q", got, p.message.Text())
	}
	if v := cardView(app.PairViews()[0], pairRow{}, nil, "", false); v.tags[0]+" · "+v.tags[1] != "Upload only · Move" {
		t.Fatalf("card tags %q", v.tags)
	}
}

// shown reports a control's own visible flag, which holds while the dialog
// itself is still hidden.
func shown(w interface{ Handle() win.HWND }) bool {
	return win.GetWindowLong(w.Handle(), win.GWL_STYLE)&win.WS_VISIBLE != 0
}

// Folder sizes are counted one walk at a time, and a reload drops what was
// queued for the old tree.
func TestPairEditorTreeCountsSizes(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	_, d, local := treeFixture(t)
	os.WriteFile(filepath.Join(local, "Docs", "a.txt"), make([]byte, 3000), 0o644)
	p := &pairEditor{owner: d, original: config.Pair{Name: "Archive", Local: local, Remote: "/archive",
		Transport: config.ProtocolSFTP, Direction: config.DirUpload}}
	if err := p.create(); err != nil {
		t.Fatal(err)
	}
	defer p.dialog.Dispose()
	fillTree(t, p)
	p.tree.countSizes(p.tree.gen, p.tree.roots)
	p.tree.countSizes(p.tree.gen, p.tree.roots) // a second request queues behind the first
	docs := findNode(p.tree.roots, "Docs")
	deadline := time.Now().Add(5 * time.Second)
	callback := windows.NewCallback(func(_ win.HWND, _ uint32, _, _ uintptr) uintptr {
		if docs.sized || time.Now().After(deadline) {
			p.dialog.Cancel()
		}
		return 0
	})
	timer := win.SetTimer(p.dialog.Handle(), 1, 20, callback)
	defer win.KillTimer(p.dialog.Handle(), timer)
	p.dialog.FormBase.Run() // runs the Synchronize callbacks
	if !docs.sized || docs.size != 3000 || docs.capped {
		t.Fatalf("Docs = %+v", docs)
	}
	p.tree.mu.Lock()
	p.tree.gen++ // what a reload does
	p.tree.mu.Unlock()
	p.tree.load(local)
	p.tree.mu.Lock()
	queued := len(p.tree.jobs)
	p.tree.mu.Unlock()
	if queued != 0 {
		t.Errorf("a reload left %d size jobs queued", queued)
	}
}
