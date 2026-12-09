package core

import (
	"context"
	"os"
	"testing"

	"foldersync/internal/config"
)

// Files kept out by a pair's filters never transfer, never count, and are
// never deleted on either side, also in mirror and two-way modes.
func TestFiltersKeepFilesOutOfTheSync(t *testing.T) {
	for _, tc := range []struct {
		name      string
		direction string
		mode      string
	}{
		{"upload mirror", config.DirUpload, config.ModeMirror},
		{"two-way", config.DirTwoWay, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.pair.Direction, e.pair.OneWayMode = tc.direction, tc.mode
			e.pair.Include = []string{"*.pdf", "*.txt"}
			e.pair.Ignore = []string{"*.tmp", "cache", `re:^drafts/`}
			if err := e.pair.Normalize(); err != nil {
				t.Fatal(err)
			}
			e.write(e.locPath("docs/a.pdf"), "pdf")
			e.write(e.locPath("docs/b.docx"), "not included")
			e.write(e.locPath("docs/c.tmp"), "ignored")
			e.write(e.locPath("cache/d.txt"), "inside an ignored folder")
			e.write(e.locPath("drafts/e.txt"), "regex ignored")
			e.write(e.nasPath("server-only.docx"), "server file outside Only include")
			e.write(e.nasPath("old.tmp"), "server file in Ignore")
			got := e.sync()
			if got.Uploaded != 1 || got.DeletedRemote != 0 || got.DeletedLocal != 0 || got.Downloaded != 0 {
				t.Fatalf("summary = %+v, want only a.pdf uploaded\nlogs: %v", got, e.logs)
			}
			e.want(e.nasPath("docs/a.pdf"), "pdf")
			for _, rel := range []string{"docs/b.docx", "docs/c.tmp", "cache/d.txt", "drafts/e.txt"} {
				if exists(e.nasPath(rel)) {
					t.Errorf("%s reached the server", rel)
				}
			}
			e.want(e.nasPath("server-only.docx"), "server file outside Only include")
			e.want(e.nasPath("old.tmp"), "server file in Ignore")

			// Deleting a synced file still propagates; filtered files stay.
			os.Remove(e.locPath("docs/a.pdf"))
			os.Remove(e.nasPath("old.tmp")) // gone on the server only
			if _, err := e.syncErr(true); err != nil {
				t.Fatal(err)
			}
			if tc.mode == config.ModeMirror && exists(e.nasPath("docs/a.pdf")) {
				t.Error("mirror kept a.pdf after the source deleted it")
			}
			e.want(e.locPath("docs/c.tmp"), "ignored")
			e.want(e.locPath("cache/d.txt"), "inside an ignored folder")
			e.want(e.nasPath("server-only.docx"), "server file outside Only include")
		})
	}
}

func TestScanFilters(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"keep.pdf", "skip.docx", "sub/keep.pdf", "sub/x.tmp", "node_modules/m.pdf"} {
		p := root + "/" + rel
		os.MkdirAll(p[:len(p)-len(rel)+len(rel)-len(baseName(rel))], 0o755)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f, err := config.NewFilter([]string{"*.pdf"}, []string{"*.tmp", "node_modules"})
	if err != nil {
		t.Fatal(err)
	}
	sc, err := scanLocal(context.Background(), root, false, f)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"keep.pdf": true, "sub": true, "sub/keep.pdf": true}
	if len(sc.items) != len(want) {
		t.Fatalf("items = %v, want %v", sc.items, want)
	}
	for rel := range sc.items {
		if !want[rel] {
			t.Errorf("unexpected item %s", rel)
		}
	}
	all, err := scanLocal(context.Background(), root, false, nil)
	if err != nil || len(all.items) != 7 {
		t.Fatalf("without filters the scan found %d items (%v), want 7", len(all.items), err)
	}
}

func baseName(rel string) string {
	for i := len(rel) - 1; i >= 0; i-- {
		if rel[i] == '/' {
			return rel[i+1:]
		}
	}
	return rel
}
