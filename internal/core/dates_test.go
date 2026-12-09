package core

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/webdav"

	"foldersync/internal/config"
	"foldersync/internal/dav"
	"foldersync/internal/store"
)

// propFS is the test NAS file system. With on set it stores custom file
// properties the way Apache does, and moves them along with a renamed file.
type propFS struct {
	webdav.Dir
	on    *bool
	mu    sync.Mutex
	props map[string]map[xml.Name]webdav.Property
}

func (f *propFS) OpenFile(ctx context.Context, name string, flag int, perm os.FileMode) (webdav.File, error) {
	file, err := f.Dir.OpenFile(ctx, name, flag, perm)
	if err != nil || !*f.on {
		return file, err
	}
	return &propFile{File: file, fs: f, name: path.Clean("/" + name)}, nil
}

func (f *propFS) Rename(ctx context.Context, oldName, newName string) error {
	if err := f.Dir.Rename(ctx, oldName, newName); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	o, n := path.Clean("/"+oldName), path.Clean("/"+newName)
	delete(f.props, n)
	if p, ok := f.props[o]; ok {
		f.props[n] = p
		delete(f.props, o)
	}
	return nil
}

func (f *propFS) RemoveAll(ctx context.Context, name string) error {
	f.mu.Lock()
	delete(f.props, path.Clean("/"+name))
	f.mu.Unlock()
	return f.Dir.RemoveAll(ctx, name)
}

type propFile struct {
	webdav.File
	fs   *propFS
	name string
}

func (p *propFile) DeadProps() (map[xml.Name]webdav.Property, error) {
	p.fs.mu.Lock()
	defer p.fs.mu.Unlock()
	out := map[xml.Name]webdav.Property{}
	for k, v := range p.fs.props[p.name] {
		out[k] = v
	}
	return out, nil
}

func (p *propFile) Patch(patches []webdav.Proppatch) ([]webdav.Propstat, error) {
	p.fs.mu.Lock()
	defer p.fs.mu.Unlock()
	if p.fs.props[p.name] == nil {
		p.fs.props[p.name] = map[xml.Name]webdav.Property{}
	}
	ps := webdav.Propstat{Status: http.StatusOK}
	for _, pt := range patches {
		for _, pr := range pt.Props {
			if pt.Remove {
				delete(p.fs.props[p.name], pr.XMLName)
			} else {
				p.fs.props[p.name][pr.XMLName] = pr
			}
			ps.Props = append(ps.Props, webdav.Property{XMLName: pr.XMLName})
		}
	}
	return []webdav.Propstat{ps}, nil
}

// times returns the modification time of every file and folder under root,
// in nanoseconds, keyed by relative path.
func times(t *testing.T, root string) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		out[filepath.ToSlash(rel)] = fi.ModTime().UnixNano()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sameTimes(t *testing.T, when string, before, after map[string]int64) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("%s: %d entries before, %d after", when, len(before), len(after))
	}
	for p, b := range before {
		if a, ok := after[p]; !ok || a != b {
			t.Fatalf("%s: the date of %q changed from %s to %s", when, p,
				time.Unix(0, b).Format(time.RFC3339Nano), time.Unix(0, a).Format(time.RFC3339Nano))
		}
	}
}

// seedOld writes files whose dates lie in the past and carry a fraction of a second.
func seedOld(e *env) {
	old := time.Date(2019, 3, 14, 9, 26, 53, 589793200, time.UTC)
	for i, rel := range []string{"a.txt", "sub/b.bin", "sub/deep/c #1.txt", "empty.dat"} {
		p := e.locPath(rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		content := []byte("content of " + rel)
		if rel == "empty.dat" {
			content = nil
		}
		if err := os.WriteFile(p, content, 0o644); err != nil {
			e.t.Fatal(err)
		}
		mt := old.Add(time.Duration(i) * 37 * time.Hour)
		os.Chtimes(p, mt, mt)
	}
	for _, d := range []string{"sub/deep", "sub", ""} {
		os.Chtimes(e.locPath(d), old, old)
	}
}

// The reported fault: files went up to the NAS, and a later run brought them
// back with the upload time as their date. Uploading reads a file and nothing
// else, so every local date must stay as it was, run after run, in every
// direction mode, against a NAS that behaves like Apache.
func TestUploadNeverChangesLocalDates(t *testing.T) {
	for _, dir := range []string{config.DirTwoWay, config.DirUpload} {
		for _, props := range []bool{false, true} {
			name := dir + "/plain NAS"
			if props {
				name = dir + "/NAS stores dates"
			}
			t.Run(name, func(t *testing.T) {
				e := newEnv(t)
				e.weakStat, e.props = true, props
				e.pair.Direction = dir
				seedOld(e)
				before := times(t, e.local)
				s := e.sync()
				if s.Uploaded != 4 || s.Downloaded != 0 {
					t.Fatalf("first run: %+v %v", s, e.logs)
				}
				sameTimes(t, "after the upload run", before, times(t, e.local))
				for i := 2; i <= 4; i++ {
					s = e.sync()
					if s.Uploaded+s.Downloaded+s.Conflicts+s.DeletedLocal+s.DeletedRemote != 0 {
						t.Fatalf("run %d must do nothing: %+v %v", i, s, e.logs)
					}
					sameTimes(t, "after a later run", before, times(t, e.local))
				}
			})
		}
	}
}

// A sync database written by an older build holds the weak tag of the first
// answer. The next run must not read that as a change on the NAS.
func TestStateFromOlderBuildDownloadsNothing(t *testing.T) {
	e := newEnv(t)
	seedOld(e)
	e.sync()
	st, _ := e.db.Load(e.pair.ID)
	for rel, rec := range st {
		if !rec.Dir {
			rec.RVer = "W/" + rec.RVer
			e.db.Put(e.pair.ID, rel, rec)
		}
	}
	before := times(t, e.local)
	if s := e.sync(); s.Uploaded+s.Downloaded != 0 {
		t.Fatalf("must do nothing: %+v %v", s, e.logs)
	}
	sameTimes(t, "after the run", before, times(t, e.local))
}

// When the NAS reports a change but the bytes are the same as the local
// file, the local file stays as it is, date included.
func TestIdenticalContentIsNeverRewritten(t *testing.T) {
	e := newEnv(t)
	seedOld(e)
	e.sync()
	st, _ := e.db.Load(e.pair.ID)
	for rel, rec := range st {
		if !rec.Dir {
			rec.RVer = "something else"
			e.db.Put(e.pair.ID, rel, rec)
		}
	}
	before := times(t, e.local)
	if s := e.sync(); s.Downloaded != 0 || s.Uploaded != 0 {
		t.Fatalf("identical files must not be replaced: %+v %v", s, e.logs)
	}
	sameTimes(t, "after the run", before, times(t, e.local))
	if s := e.sync(); s.Downloaded != 0 {
		t.Fatalf("the check must settle the state: %+v %v", s, e.logs)
	}
}

// second returns a second machine that syncs with the same NAS folder.
func second(e *env) *env {
	o := *e
	o.local = e.t.TempDir()
	db, err := store.Open(filepath.Join(e.t.TempDir(), "state.db"), time.Second)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { db.Close() })
	o.db = db
	o.pair.Local = o.local
	return &o
}

// A file keeps its original date on its way through the NAS to another machine.
func TestDatesTravelToOtherMachines(t *testing.T) {
	a := newEnv(t)
	a.weakStat, a.props = true, true
	seedOld(a)
	a.sync()
	b := second(a)
	if s := b.sync(); s.Downloaded != 4 {
		t.Fatalf("second machine: %+v %v", s, b.logs)
	}
	ta, tb := times(t, a.local), times(t, b.local)
	for _, rel := range []string{"a.txt", "sub/b.bin", "sub/deep/c #1.txt", "empty.dat"} {
		if ta[rel] != tb[rel] {
			t.Fatalf("%s: date %s on the first machine, %s on the second", rel,
				time.Unix(0, ta[rel]).UTC().Format(time.RFC3339Nano), time.Unix(0, tb[rel]).UTC().Format(time.RFC3339Nano))
		}
	}
	// A file edited on the NAS itself has no stored date any more: the NAS
	// time counts, not the stale one.
	a.write(a.nasPath("a.txt"), "edited on the nas")
	fi, _ := os.Stat(a.nasPath("a.txt"))
	b.sync()
	lfi, _ := os.Stat(b.locPath("a.txt"))
	if !lfi.ModTime().Equal(fi.ModTime()) {
		t.Fatalf("edited on the NAS: local date %s, NAS date %s", lfi.ModTime(), fi.ModTime())
	}
}

// Without date storage on the NAS the sync still works and reports no error.
func TestNASWithoutDateStorage(t *testing.T) {
	a := newEnv(t)
	seedOld(a)
	a.sync()
	b := second(a)
	if s := b.sync(); s.Downloaded != 4 || s.Warnings != 0 {
		t.Fatalf("second machine: %+v %v", s, b.logs)
	}
}

// Folders that the NAS or the operating system keeps for itself never sync.
func TestSystemNamesAreIgnored(t *testing.T) {
	e := newEnv(t)
	e.write(e.locPath("keep.txt"), "keep")
	e.write(e.locPath("@eaDir/keep.txt/SYNO@.fileindexdb"), "index")
	e.write(e.locPath(".DS_Store"), "mac")
	e.write(e.locPath("sub/Thumbs.db"), "thumbs")
	e.write(e.locPath("sub/desktop.ini"), "ini")
	e.write(e.locPath("~$Report.docx"), "office owner file")
	e.write(e.locPath("~WRL0003.tmp"), "office save in progress")
	e.write(e.locPath("setup.exe.crdownload"), "half a download")
	e.write(e.locPath("movie.mkv.part"), "half a download")
	e.write(e.nasPath("big.iso.partial"), "half a download")
	e.write(e.nasPath("#recycle/old.txt"), "deleted earlier")
	e.write(e.nasPath("sub/@eaDir/x"), "index")
	e.write(e.nasPath("#snapshot/x"), "snap")
	s := e.sync()
	if s.Uploaded != 1 || s.Downloaded != 0 {
		t.Fatalf("only keep.txt may move: %+v %v", s, e.logs)
	}
	for _, p := range []string{e.locPath("#recycle"), e.locPath("#snapshot"), e.locPath("sub/@eaDir"),
		e.nasPath("@eaDir"), e.nasPath(".DS_Store"), e.nasPath("sub/Thumbs.db"), e.nasPath("sub/desktop.ini")} {
		if _, err := os.Stat(p); err == nil {
			t.Fatalf("%s must not exist", p)
		}
	}
	// A pair that synced such a folder before forgets it and deletes nothing.
	e.db.Put(e.pair.ID, "#recycle", store.Rec{Dir: true})
	e.db.Put(e.pair.ID, "#recycle/old.txt", store.Rec{LSize: 15, LMtime: 1, RVer: "x"})
	e.write(e.locPath("#recycle/old.txt"), "deleted earlier")
	e.pair.Direction, e.pair.OneWayMode = config.DirDownload, config.ModeMirror
	s = e.sync()
	if s.DeletedLocal+s.DeletedRemote != 0 {
		t.Fatalf("ignored names must never be deleted: %+v %v", s, e.logs)
	}
	e.want(e.locPath("#recycle/old.txt"), "deleted earlier")
	e.want(e.nasPath("#recycle/old.txt"), "deleted earlier")
}

func TestLocalTimestampOnlyChangeLeavesNASFileUntouched(t *testing.T) {
	e := newEnv(t)
	e.props = true
	e.write(e.locPath("report.txt"), "report")
	e.sync()
	before, err := os.Stat(e.nasPath("report.txt"))
	if err != nil {
		t.Fatal(err)
	}
	newDate := time.Date(2022, 7, 1, 10, 20, 30, 890100, time.UTC)
	if err := os.Chtimes(e.locPath("report.txt"), time.Time{}, newDate); err != nil {
		t.Fatal(err)
	}
	local := times(t, e.local)
	for range 2 {
		if s := e.sync(); s.Uploaded+s.Downloaded != 0 {
			t.Fatalf("date-only edit caused a transfer: %+v %v", s, e.logs)
		}
		after, err := os.Stat(e.nasPath("report.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if !after.ModTime().Equal(before.ModTime()) {
			t.Fatalf("NAS file date changed from %v to %v", before.ModTime(), after.ModTime())
		}
		sameTimes(t, "after local date-only edit", local, times(t, e.local))
	}
}

func TestNASDateStampIsBoundToFileVersion(t *testing.T) {
	e := dav.Entry{Size: 10, ModTime: time.Date(2024, 2, 3, 4, 5, 6, 0, time.UTC), ETag: "\"old\""}
	e.Stamp = stampFor(0, e)
	e.ETag = "W/" + e.ETag
	if got := ritemOf(e).Mtime; !got.Equal(time.Unix(0, 0)) {
		t.Fatalf("expected the original epoch timestamp with a weak ETag, got %v", got)
	}
	e.ETag = "\"different\""
	if got := ritemOf(e).Mtime; !got.Equal(e.ModTime) {
		t.Fatalf("a content version change must invalidate the old date, got %v", got)
	}
	e.Stamp = fmt.Sprintf("%d;%d;%d", time.Unix(123, 0).UnixNano(), e.Size, e.ModTime.Unix())
	if got := ritemOf(e).Mtime; !got.Equal(time.Unix(123, 0)) {
		t.Fatalf("could not read the legacy three-field date record, got %v", got)
	}
}

func TestUploadReportsWhenNASDiscardsModifiedDate(t *testing.T) {
	e := newEnv(t)
	e.ignoreStamp = true
	e.write(e.locPath("report.txt"), "report")
	if s := e.sync(); s.Uploaded != 1 || s.Warnings != 1 {
		t.Fatalf("expected an upload with one date warning: %+v %v", s, e.logs)
	}
	if !strings.Contains(strings.Join(e.logs, "\n"), "warn: could not confirm the original modified date") {
		t.Fatalf("the successful status hid a discarded date: %v", e.logs)
	}
}

func TestMissingNASModifiedDateKeepsLocalConflictInPlace(t *testing.T) {
	e := newEnv(t)
	e.write(e.locPath("report.txt"), "local report")
	e.write(e.nasPath("report.txt"), "remote report with different content")
	before := times(t, e.local)
	r := &run{ctx: context.Background(), pair: e.pair, c: e.c, db: e.db, logf: func(_, _ string) {}}
	l := litem{Size: int64(len("local report")), Mtime: before["report.txt"]}
	ri := ritem{Size: int64(len("remote report with different content"))}
	for _, direction := range []string{config.DirDownload, config.DirTwoWay} {
		r.pair.Direction = direction
		if err := r.resolve("report.txt", l, ri, nil); !errors.Is(err, errMissingModifiedDate) {
			t.Fatalf("expected a safe skip for %s, got %v", direction, err)
		}
	}
	sameTimes(t, "after skipping a missing NAS date", before, times(t, e.local))
	e.want(e.locPath("report.txt"), "local report")
}

func TestFileCopyPreservesModifiedDate(t *testing.T) {
	directory := t.TempDir()
	src, dst := filepath.Join(directory, "source.txt"), filepath.Join(directory, "copy.txt")
	if err := os.WriteFile(src, []byte("file data"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2012, 5, 6, 7, 8, 9, 1234500, time.UTC)
	if err := os.Chtimes(src, time.Time{}, old); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(src, dst); err != nil {
		t.Fatal(err)
	}
	got := times(t, directory)
	if got["source.txt"] != got["copy.txt"] || got["source.txt"] != old.UnixNano() {
		t.Fatalf("source and destination dates were not preserved: %v", got)
	}
}

func TestInProgressFileNamesAreIgnored(t *testing.T) {
	for name, want := range map[string]bool{
		"~$Report.docx": true, "~WRL0003.tmp": true, "~DF1234.TMP": true, "setup.exe.crdownload": true,
		"movie.mkv.part": true, "ISO.PARTIAL": true, "report.tmp": false, "~notes.txt": false,
		"partial.txt": false, "department.docx": false, "Report.docx": false,
	} {
		if got := IsIgnoredSyncName(name); got != want {
			t.Errorf("IsIgnoredSyncName(%q) = %v, want %v", name, got, want)
		}
	}
}
