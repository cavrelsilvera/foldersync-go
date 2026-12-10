package config

import (
	"bytes"
	"encoding/json"
	"runtime"
	"testing"
)

func TestFilterPatterns(t *testing.T) {
	cases := []struct {
		include, ignore []string
		rel             string
		dir             bool
		skip            bool
	}{
		{nil, nil, "a/b.txt", false, false},
		{nil, []string{"*.tmp"}, "x.tmp", false, true},
		{nil, []string{"*.tmp"}, "deep/down/x.tmp", false, true},
		{nil, []string{"*.tmp"}, "x.tmp.keep", false, false},
		{nil, []string{"build"}, "src/build", true, true},
		{nil, []string{"build/"}, "build", true, true},
		{nil, []string{"/build"}, "src/build", true, false},
		{nil, []string{"logs/*.log"}, "logs/a.log", false, true},
		{nil, []string{"logs/*.log"}, "logs/old/a.log", false, false},
		{nil, []string{"logs/**/*.log"}, "logs/old/a.log", false, true},
		{nil, []string{"logs/**/*.log"}, "logs/a.log", false, true},
		{nil, []string{"**/cache/**"}, "a/cache/b/c.bin", false, true},
		{nil, []string{"report-??.pdf"}, "report-01.pdf", false, true},
		{nil, []string{"report-??.pdf"}, "report-1.pdf", false, false},
		{nil, []string{"v[0-9].zip"}, "v7.zip", false, true},
		{nil, []string{"v[!0-9].zip"}, "v7.zip", false, false},
		{nil, []string{"a+b (1).txt"}, "a+b (1).txt", false, true},
		{nil, []string{`re:\.bak$`}, "dir/x.bak", false, true},
		{nil, []string{`re:^private/`}, "private/a.txt", false, true},
		{nil, []string{`re:^private/`}, "x/private/a.txt", false, false},
		{[]string{"*.pdf"}, nil, "docs/a.pdf", false, false},
		{[]string{"*.pdf"}, nil, "docs/a.docx", false, true},
		{[]string{"*.pdf"}, nil, "docs", true, false}, // folders are still searched
		{[]string{"*.pdf"}, []string{"draft*"}, "draft-1.pdf", false, true},
		{[]string{"re:^reports/.*\\.xlsx$"}, nil, "reports/q1.xlsx", false, false},
		{[]string{"re:^reports/.*\\.xlsx$"}, nil, "q1.xlsx", false, true},
		{[]string{"  ", "# comment"}, []string{""}, "anything", false, false},
	}
	for _, c := range cases {
		f, err := NewFilter(c.include, c.ignore)
		if err != nil {
			t.Fatalf("NewFilter(%q, %q): %v", c.include, c.ignore, err)
		}
		if got := f.Skip(c.rel, c.dir); got != c.skip {
			t.Errorf("include %q ignore %q: Skip(%q, dir=%v) = %v, want %v", c.include, c.ignore, c.rel, c.dir, got, c.skip)
		}
	}
}

func TestFilterCase(t *testing.T) {
	f, _ := NewFilter(nil, []string{"*.TMP", "re:secret"})
	want := runtime.GOOS == "windows"
	if got := f.Skip("a.tmp", false); got != want {
		t.Errorf("Skip(a.tmp) = %v, want %v on %s", got, want, runtime.GOOS)
	}
	if got := f.Skip("SECRET.txt", false); got != want {
		t.Errorf("Skip(SECRET.txt) = %v, want %v on %s", got, want, runtime.GOOS)
	}
}

func TestFilterIgnoredCoversFolders(t *testing.T) {
	f, _ := NewFilter([]string{"*.pdf"}, []string{"node_modules"})
	if !f.Ignored("web/node_modules/pkg/index.js") || f.Ignored("web/src/index.js") {
		t.Fatal("Ignored must match a file inside an ignored folder only")
	}
	if f.Included("a.txt") || !f.Included("a.pdf") {
		t.Fatal("Included must follow Only include")
	}
	var none *Filter
	if none.Skip("x", false) || none.Ignored("x") || !none.Included("x") {
		t.Fatal("a nil filter keeps everything")
	}
}

func TestFilterRejectsBadLines(t *testing.T) {
	for _, line := range []string{"re:(", "re:[a-", "/"} {
		if _, err := CompilePattern(line); err == nil {
			t.Errorf("CompilePattern(%q) accepted a bad line", line)
		}
	}
	p := Pair{Local: t.TempDir(), Remote: "/x", Ignore: []string{"re:("}}
	if err := p.Normalize(); err == nil {
		t.Fatal("Normalize accepted an invalid regular expression")
	}
}

func TestPairWithoutFiltersLoadsUnchanged(t *testing.T) {
	var p Pair
	if err := json.Unmarshal([]byte(`{"id":"a","local":"C:\\x","remote":"/x","direction":"upload","oneWayMode":"copy","conflict":"keep-both"}`), &p); err != nil {
		t.Fatal(err)
	}
	if p.Include != nil || p.Ignore != nil {
		t.Fatalf("filters = %q %q, want none", p.Include, p.Ignore)
	}
	f, err := NewFilter(p.Include, p.Ignore)
	if err != nil || f != nil {
		t.Fatalf("NewFilter = %v, %v; want nil filter", f, err)
	}
	out, _ := json.Marshal(p)
	if bytes.Contains(out, []byte(`"include"`)) || bytes.Contains(out, []byte(`"ignore"`)) {
		t.Fatalf("empty filters were saved: %s", out)
	}
}

func TestPairFilterSkipSubfolders(t *testing.T) {
	f, err := PairFilter(Pair{SkipSubfolders: true, Ignore: []string{"*.tmp"}})
	if err != nil || !f.TopOnly() {
		t.Fatalf("filter %v, err %v", f, err)
	}
	for _, c := range []struct {
		rel  string
		dir  bool
		skip bool
	}{
		{"a.txt", false, false},
		{"a.tmp", false, true},
		{"sub", true, true},
		{"sub/a.txt", false, true},
		{"sub/deep", true, true},
	} {
		if got := f.OutOfScope(c.rel, c.dir); got != c.skip {
			t.Errorf("OutOfScope(%q, %v) = %v, want %v", c.rel, c.dir, got, c.skip)
		}
	}
	if !f.Ignored("sub/a.txt") || f.Ignored("a.txt") {
		t.Error("Ignored should leave out files in subfolders only")
	}
	if f, _ := PairFilter(Pair{SyncTempFiles: true}); f != nil || f.TopOnly() {
		t.Error("every folder and no lists should give no filter")
	}
}

func TestSkipTempFilesIsOnByDefault(t *testing.T) {
	if f, _ := PairFilter(Pair{SyncTempFiles: true}); f.Ignored("DOC_PRT1_FULL_2.7z.001.tmp") {
		t.Fatal("with the option off, .tmp files sync")
	}
	f, err := PairFilter(Pair{})
	if err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]bool{
		"report.tmp": true, "a/b/x.TEMP": true, "doc.txt": false, "tmp/doc.txt": false, "tmp.txt": false,
	} {
		if got := f.Ignored(rel); got != want {
			t.Errorf("Ignored(%q) = %v, want %v", rel, got, want)
		}
	}
	if !f.System("report.tmp") || f.System("doc.txt") {
		t.Error("System should name the files the list skips")
	}
}

// The built-in temporary-file list ignores letter case everywhere; the
// pair's own patterns ignore it only on Windows.
func TestBuiltInListsIgnoreCaseOnEverySystem(t *testing.T) {
	f, err := PairFilter(Pair{Ignore: []string{"*.log", "build/out"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"X.TMP", "home/user/docs/Report.Temp", "a/b/c.tMp"} {
		if !f.Ignored(rel) {
			t.Errorf("Ignored(%q) = false, want true on %s", rel, runtime.GOOS)
		}
	}
	upper := runtime.GOOS == "windows"
	for _, rel := range []string{"var/log/APP.LOG", "BUILD/OUT"} {
		if got := f.Ignored(rel); got != upper {
			t.Errorf("Ignored(%q) = %v, want %v on %s", rel, got, upper, runtime.GOOS)
		}
	}
	for _, rel := range []string{"var/log/app.log", "build/out/x.bin"} {
		if !f.Ignored(rel) {
			t.Errorf("Ignored(%q) = false, want true", rel)
		}
	}
}
