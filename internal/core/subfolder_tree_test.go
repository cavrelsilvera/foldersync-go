package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"foldersync/internal/config"
)

func TestExcludedFoldersInASync(t *testing.T) {
	e := newEnv(t)
	e.pair.Direction, e.pair.OneWayMode = config.DirUpload, config.ModeMirror
	e.write(e.locPath("keep/a.txt"), "a")
	e.write(e.locPath("Photos/2019/old.jpg"), "old")
	e.write(e.locPath("Photos/2020/new.jpg"), "new")
	e.sync()
	e.want(e.nasPath("Photos/2019/old.jpg"), "old")

	// Excluding a synced folder leaves its server copies and records alone,
	// even when the local files go away in mirror mode.
	e.pair.ExcludeFolders = []string{"Photos/2019"}
	if err := e.pair.Normalize(); err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(e.locPath("Photos/2019"))
	e.write(e.nasPath("Photos/2019/server-only.jpg"), "s")
	e.write(e.locPath("Photos/2019b/x.jpg"), "x")
	got, err := e.syncErr(false)
	if err != nil || got.DeletedRemote != 0 {
		t.Fatalf("summary %+v, %v", got, err)
	}
	e.want(e.nasPath("Photos/2019/old.jpg"), "old")
	e.want(e.nasPath("Photos/2019/server-only.jpg"), "s")
	e.want(e.nasPath("Photos/2019b/x.jpg"), "x")
	state, _ := e.db.Load(e.pair.ID)
	if _, ok := state["Photos/2019/old.jpg"]; !ok {
		t.Error("the record of a file in an excluded folder was dropped")
	}

	// New files in an excluded folder are not sent.
	e.write(e.locPath("Photos/2019/later.jpg"), "l")
	e.sync()
	if exists(e.nasPath("Photos/2019/later.jpg")) {
		t.Error("a file in an excluded folder was uploaded")
	}
}

func TestListSubfoldersStates(t *testing.T) {
	local := t.TempDir()
	for _, dir := range []string{"Docs/old/2019", "Docs/new", "Music", "node_modules", "@eaDir", ".fsync-trash/x", "Photos/2019"} {
		os.MkdirAll(filepath.Join(local, filepath.FromSlash(dir)), 0o755)
	}
	os.WriteFile(filepath.Join(local, "file.txt"), []byte("x"), 0o644)
	p := config.Pair{Local: local, Ignore: []string{"node_modules"}, ExcludeFolders: []string{"Docs/old", "Music"}}

	top, err := ListSubfolders(p, "")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]FolderState{"@eaDir": FolderAlwaysSkipped, "Docs": FolderPartial, "Music": FolderExcluded,
		"node_modules": FolderByPattern, "Photos": FolderIncluded}
	if len(top) != len(want) {
		t.Fatalf("rows %+v", top)
	}
	for _, row := range top {
		if want[row.Name] != row.State {
			t.Errorf("%s: %s, want %s", row.Name, row.State, want[row.Name])
		}
		if row.Name == "node_modules" && row.Pattern != "node_modules" {
			t.Errorf("pattern %q", row.Pattern)
		}
	}
	docs, err := ListSubfolders(p, "Docs")
	if err != nil || len(docs) != 2 || docs[0].Rel != "Docs/new" || docs[0].State != FolderIncluded ||
		docs[1].State != FolderExcluded || docs[1].Inherited {
		t.Fatalf("Docs: %+v %v", docs, err)
	}
	inside, _ := ListSubfolders(p, "Docs/old")
	if len(inside) != 1 || inside[0].State != FolderExcluded || !inside[0].Inherited {
		t.Fatalf("inside an excluded folder: %+v", inside)
	}
	p.SkipSubfolders = true
	off, _ := ListSubfolders(p, "")
	for _, row := range off {
		if row.State == FolderIncluded || row.State == FolderPartial {
			t.Errorf("%s with Include subfolders off: %s", row.Name, row.State)
		}
	}
}

func TestFolderSizeCountsAndStops(t *testing.T) {
	local := t.TempDir()
	os.MkdirAll(filepath.Join(local, "a", "b"), 0o755)
	os.WriteFile(filepath.Join(local, "a", "one"), make([]byte, 100), 0o644)
	os.WriteFile(filepath.Join(local, "a", "b", "two"), make([]byte, 50), 0o644)
	os.MkdirAll(filepath.Join(local, "a", trashDir), 0o755)
	os.WriteFile(filepath.Join(local, "a", trashDir, "gone"), make([]byte, 1000), 0o644)
	p := config.Pair{Local: local}
	size, files, err := FolderSize(context.Background(), p, "a", nil)
	if err != nil || size != 150 || files != 2 {
		t.Fatalf("size %d files %d %v", size, files, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := FolderSize(ctx, p, "a", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled count: %v", err)
	}
	if _, _, err := FolderSize(context.Background(), p, "../x", nil); err == nil {
		t.Fatal("a folder outside the pair was counted")
	}
}

func TestWhyLeftOut(t *testing.T) {
	p := config.Pair{Include: []string{"*.pdf", "*.log"}, Ignore: []string{"logs", "*.bak"}, ExcludeFolders: []string{"drafts"}}
	for rel, want := range map[string]string{
		"report.pdf":           "",
		`a\b\report.pdf`:       "",
		"drafts/x.pdf":         "folder 'drafts' is unticked",
		"logs/today.log":       "matches Ignore pattern logs",
		"a/old.bak":            "matches Ignore pattern *.bak",
		"a/copy.TMP":           "temporary file",
		"@eaDir/x.pdf":         "always skipped (@eaDir)",
		"notes.txt":            "not in Only include",
		".fsync-trash/x/a.pdf": "FolderSync's own file",
		"draftsx/a.pdf":        "",
	} {
		if got, err := WhyLeftOut(p, rel); err != nil || got != want {
			t.Errorf("WhyLeftOut(%q) = %q, %v; want %q", rel, got, err, want)
		}
	}
	p.SkipSubfolders = true
	if got, _ := WhyLeftOut(p, "a/report.pdf"); got != "Include subfolders is off" {
		t.Errorf("top only: %q", got)
	}
	// RowStates follows an edited exclude list without reading the disk.
	rows := []Subfolder{{Name: "drafts", Rel: "drafts"}, {Name: "logs", Rel: "logs"}, {Name: "a", Rel: "a"}}
	p.SkipSubfolders = false
	p.ExcludeFolders = []string{"a/b"}
	got, err := RowStates(p, rows)
	if err != nil || got[0].State != FolderIncluded || got[1].State != FolderByPattern || got[2].State != FolderPartial {
		t.Fatalf("%+v %v", got, err)
	}
}
