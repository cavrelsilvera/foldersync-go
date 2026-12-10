package core

import (
	"context"
	"os"
	"testing"

	"foldersync/internal/config"
)

// With Include subfolders off only files directly in the pair folder sync.
// Subfolders are never created, deleted or trashed on either side, and their
// sync records survive, so turning the option back on finds nothing deleted.
func TestSkipSubfoldersLeavesThemAlone(t *testing.T) {
	for _, tc := range []struct {
		name      string
		direction string
		mode      string
	}{
		{"upload copy", config.DirUpload, config.ModeCopy},
		{"upload mirror", config.DirUpload, config.ModeMirror},
		{"download mirror", config.DirDownload, config.ModeMirror},
		{"two-way", config.DirTwoWay, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.pair.Direction, e.pair.OneWayMode = tc.direction, tc.mode
			if err := e.pair.Normalize(); err != nil {
				t.Fatal(err)
			}
			// Synced once with subfolders, so both sides and the records hold them.
			src, dst := e.locPath, e.nasPath
			if tc.direction == config.DirDownload {
				src, dst = e.nasPath, e.locPath
			}
			e.write(src("top.txt"), "top")
			e.write(src("sub/a.txt"), "a")
			e.write(src("sub/deep/b.txt"), "b")
			e.sync()
			e.want(dst("sub/deep/b.txt"), "b")

			e.pair.SkipSubfolders = true
			os.Remove(src("sub/a.txt"))              // gone at the source while off
			e.write(src("sub/new.txt"), "new")       // new at the source while off
			e.write(dst("other/x.txt"), "dest only") // a folder only the destination has
			os.MkdirAll(src("empty"), 0o755)
			e.write(src("top2.txt"), "top2")
			got, err := e.syncErr(true)
			if err != nil {
				t.Fatal(err)
			}
			if got.DeletedLocal+got.DeletedRemote != 0 {
				t.Fatalf("deleted with subfolders off: %+v\nlogs: %v", got, e.logs)
			}
			e.want(dst("top2.txt"), "top2")
			e.want(dst("sub/a.txt"), "a")
			e.want(dst("other/x.txt"), "dest only")
			e.want(src("sub/deep/b.txt"), "b")
			if exists(dst("sub/new.txt")) || exists(dst("empty")) {
				t.Fatal("a subfolder change reached the other side")
			}
			if tc.direction == config.DirTwoWay && exists(src("other/x.txt")) {
				t.Fatal("two-way copied a subfolder back")
			}
			state, err := e.db.Load(e.pair.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, rel := range []string{"sub", "sub/a.txt", "sub/deep/b.txt"} {
				if _, ok := state[rel]; !ok {
					t.Errorf("the record of %s was dropped while subfolders were off", rel)
				}
			}

			// Back on: unchanged subfolder files are not taken for deletions.
			e.pair.SkipSubfolders = false
			os.Remove(dst("other/x.txt"))
			got = e.sync()
			e.want(dst("sub/deep/b.txt"), "b")
			e.want(src("sub/deep/b.txt"), "b")
			e.want(dst("sub/new.txt"), "new")
			// Only the file really removed at the source while off is removed now.
			want := 1
			if tc.mode == config.ModeCopy {
				want = 0
			}
			if got.DeletedLocal+got.DeletedRemote != want || exists(dst("sub/a.txt")) != (want == 0) {
				t.Fatalf("turning subfolders back on: %+v, want %d deletion\nlogs: %v", got, want, e.logs)
			}
		})
	}
}

func TestScanSkipsSubfolders(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"a.txt", "sub/b.txt", "sub/deep/c.txt"} {
		p := root + "/" + rel
		os.MkdirAll(p[:len(p)-len(baseName(rel))], 0o755)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f, err := config.PairFilter(config.Pair{SkipSubfolders: true, Include: []string{"*.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	sc, err := scanLocal(context.Background(), root, false, f)
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.items) != 1 {
		t.Fatalf("items = %v, want only a.txt", sc.items)
	}
	if _, ok := sc.items["a.txt"]; !ok {
		t.Fatalf("items = %v, want a.txt", sc.items)
	}
	if f, _ := config.PairFilter(config.Pair{SyncTempFiles: true}); f != nil {
		t.Fatal("a pair with every folder and no filters should get no filter")
	}
}
