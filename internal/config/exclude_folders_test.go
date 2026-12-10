package config

import (
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestNormalizeExcludeFolders(t *testing.T) {
	p := Pair{Local: t.TempDir(), Remote: "/x", Direction: DirUpload,
		ExcludeFolders: []string{`Photos\2019\`, "/photos/2019/raw", "Music", "Photos/2019", " Videos/old "}}
	if err := p.Normalize(); err != nil {
		t.Fatal(err)
	}
	want := []string{"Music", "Photos/2019", "Videos/old"}
	if runtime.GOOS != "windows" {
		want = []string{"Music", "Photos/2019", "Videos/old", "photos/2019/raw"} // case counts here
	}
	if !slices.Equal(p.ExcludeFolders, want) {
		t.Fatalf("got %q, want %q", p.ExcludeFolders, want)
	}
	for _, bad := range []string{"..", "a/../../b", "/", "."} {
		p := Pair{Local: t.TempDir(), Remote: "/x", Direction: DirUpload, ExcludeFolders: []string{bad}}
		if err := p.Normalize(); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	// "-" and "." sort before "/", so a covered folder need not follow its parent.
	for _, list := range [][]string{{"a", "a-b", "a/c"}, {"a", "a.b", "a/c"}} {
		got, err := normalizeFolders(list)
		if err != nil || !slices.Equal(got, list[:2]) {
			t.Errorf("normalizeFolders(%q) = %q, %v", list, got, err)
		}
	}
	if p := (Pair{}); p.ExcludeFolders != nil {
		t.Fatal("a pair without the field has excluded folders")
	}
}

func TestExcludedFoldersLeaveFilesOut(t *testing.T) {
	f, err := PairFilter(Pair{SyncTempFiles: true, ExcludeFolders: []string{"Photos/2019", "cache"}})
	if err != nil || f == nil {
		t.Fatal(f, err)
	}
	windows := runtime.GOOS == "windows"
	for _, c := range []struct {
		rel  string
		dir  bool
		want bool
	}{
		{"Photos/2019", true, true},
		{"Photos/2019/a.jpg", false, true},
		{"Photos/2019/raw/b.cr2", false, true},
		{"cache/x", false, true},
		{"Photos", true, false},
		{"Photos/2020/a.jpg", false, false},
		{"Photos/20190/a.jpg", false, false}, // a name that only starts the same
		{"other/cache/x", false, false},      // a folder path, not a name
		{"PHOTOS/2019/a.jpg", false, windows},
	} {
		if got := f.Skip(c.rel, c.dir); got != c.want {
			t.Errorf("Skip(%q) = %v, want %v", c.rel, got, c.want)
		}
		if got := f.Ignored(c.rel); got != c.want {
			t.Errorf("Ignored(%q) = %v, want %v", c.rel, got, c.want)
		}
		if got := f.OutOfScope(c.rel, c.dir); got != c.want {
			t.Errorf("OutOfScope(%q) = %v, want %v", c.rel, got, c.want)
		}
	}
	if f, _ := PairFilter(Pair{SyncTempFiles: true}); f != nil {
		t.Fatal("a pair without filters should keep its nil filter")
	}
}

func TestTickAndUntickFolders(t *testing.T) {
	list, err := ExcludeFolder([]string{"A/b/c", "A/d", "Z"}, "A")
	if err != nil || !slices.Equal(list, []string{"A", "Z"}) {
		t.Fatalf("untick A: %q %v", list, err)
	}
	if _, err := IncludeFolder(list, "A/b"); err == nil || !strings.Contains(err.Error(), `"A"`) {
		t.Fatalf("ticking a folder inside an excluded one: %v", err)
	}
	if ExcludedAbove(list, "A/b") != "A" || ExcludedAbove(list, "A") != "" {
		t.Fatal("ExcludedAbove")
	}
	if list, err = IncludeFolder(list, "A"); err != nil || !slices.Equal(list, []string{"Z"}) {
		t.Fatalf("tick A: %q %v", list, err)
	}
	// Ticking a partly synced folder takes everything below it back.
	list, _ = ExcludeFolder(list, "M/n/o")
	list, _ = ExcludeFolder(list, "M/p")
	if !FolderHasExcluded(list, "M") || !FolderHasExcluded(list, "") || FolderHasExcluded(list, "M/p") {
		t.Fatal("FolderHasExcluded")
	}
	if list, err = IncludeFolder(list, "M"); err != nil || !slices.Equal(list, []string{"Z"}) {
		t.Fatalf("tick partial M: %q %v", list, err)
	}
	if _, err := ExcludeFolder(list, ""); err == nil {
		t.Fatal("the pair folder itself was excluded")
	}
	if runtime.GOOS == "windows" {
		if list, _ := ExcludeFolder([]string{"docs/old"}, "Docs"); !slices.Equal(list, []string{"Docs"}) {
			t.Fatalf("case on Windows: %q", list)
		}
	} else if list, _ := ExcludeFolder([]string{"docs/old"}, "Docs"); len(list) != 2 {
		t.Fatalf("case elsewhere: %q", list)
	}
}
