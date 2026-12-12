package core

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/remote"
	"foldersync/internal/store"
)

// dirRemote is a server kept in a local folder, in the same process: no
// network, so these tests run anywhere.
type dirRemote struct{ root string }

func (c dirRemote) abs(p string) string {
	return filepath.Join(c.root, filepath.FromSlash(path.Clean("/"+p)))
}

func (c dirRemote) entry(p string, fi fs.FileInfo) remote.Entry {
	return remote.Entry{Path: path.Clean("/" + p), Name: fi.Name(), IsDir: fi.IsDir(), Size: fi.Size(), ModTime: fi.ModTime()}
}

func (c dirRemote) Close() {}

func (c dirRemote) List(_ context.Context, p string) ([]remote.Entry, error) {
	ents, err := os.ReadDir(c.abs(p))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, remote.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var out []remote.Entry
	for _, e := range ents {
		fi, err := e.Info()
		if err != nil {
			return nil, err
		}
		out = append(out, c.entry(path.Join(p, e.Name()), fi))
	}
	return out, nil
}

func (c dirRemote) Stat(_ context.Context, p string) (remote.Entry, error) {
	fi, err := os.Stat(c.abs(p))
	if errors.Is(err, fs.ErrNotExist) {
		return remote.Entry{}, remote.ErrNotFound
	}
	if err != nil {
		return remote.Entry{}, err
	}
	return c.entry(p, fi), nil
}

func (c dirRemote) Put(_ context.Context, p string, r io.Reader, _ int64, mtime time.Time) error {
	if err := os.MkdirAll(filepath.Dir(c.abs(p)), 0o755); err != nil {
		return err
	}
	f, err := os.Create(c.abs(p))
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if !mtime.IsZero() {
		return os.Chtimes(c.abs(p), mtime, mtime)
	}
	return nil
}

func (c dirRemote) Get(_ context.Context, p string) (io.ReadCloser, int64, error) {
	f, err := os.Open(c.abs(p))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, remote.ErrNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	return f, fi.Size(), nil
}

func (c dirRemote) Mkcol(_ context.Context, p string) error { return os.Mkdir(c.abs(p), 0o755) }

func (c dirRemote) MkcolAll(_ context.Context, p string) error { return os.MkdirAll(c.abs(p), 0o755) }

func (c dirRemote) Move(_ context.Context, src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(c.abs(dst)), 0o755); err != nil {
		return err
	}
	return os.Rename(c.abs(src), c.abs(dst))
}

func (c dirRemote) MoveNew(ctx context.Context, src, dst string) error {
	if _, err := os.Stat(c.abs(dst)); err == nil {
		return fs.ErrExist
	}
	return c.Move(ctx, src, dst)
}

func (c dirRemote) Delete(_ context.Context, p string) error { return os.RemoveAll(c.abs(p)) }

// Unticked folders stay out of the sync in every direction and mode: nothing
// in them is sent, received, deleted or put in .fsync-trash, whether the
// folder is on both sides or on one side only.
func TestExcludedFoldersInEveryMode(t *testing.T) {
	for _, tc := range []struct {
		name      string
		direction string
		mode      string
		move      bool
	}{
		{"upload copy", config.DirUpload, config.ModeCopy, false},
		{"upload each version once", config.DirUpload, config.ModeUploadOnce, false},
		{"upload move", config.DirUpload, config.ModeCopy, true},
		{"upload mirror", config.DirUpload, config.ModeMirror, false},
		{"download copy", config.DirDownload, config.ModeCopy, false},
		{"download move", config.DirDownload, config.ModeCopy, true},
		{"download mirror", config.DirDownload, config.ModeMirror, false},
		{"two-way", config.DirTwoWay, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local, server := t.TempDir(), t.TempDir()
			c := dirRemote{root: server}
			loc := func(rel string) string { return filepath.Join(local, filepath.FromSlash(rel)) }
			srv := func(rel string) string { return filepath.Join(server, "data", "sync", filepath.FromSlash(rel)) }
			mt := time.Now().Add(-time.Hour).Truncate(time.Second)
			write := func(p, content string) {
				t.Helper()
				os.MkdirAll(filepath.Dir(p), 0o755)
				if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				mt = mt.Add(3 * time.Second)
				os.Chtimes(p, mt, mt)
			}
			read := func(p string) string {
				b, err := os.ReadFile(p)
				if err != nil {
					return "<missing>"
				}
				return string(b)
			}

			write(loc("keep/l.txt"), "keep local")
			write(srv("keep/s.txt"), "keep server")
			write(loc("both/l.txt"), "both local")         // excluded, on both sides
			write(srv("both/s.txt"), "both server")        //
			write(loc("both/deep/l.txt"), "both deep")     //
			write(loc("localonly/x.txt"), "local only")    // excluded, this computer only
			write(srv("serveronly/y.txt"), "server only")  // excluded, server only
			write(srv("keep/inner/s.txt"), "inner server") // excluded below an included folder
			write(loc("keep/inner/l.txt"), "inner local")  //

			db, err := store.Open(filepath.Join(t.TempDir(), "state.db"), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			pair := config.Pair{ID: "p1", Local: local, Remote: "/data/sync", Direction: tc.direction, OneWayMode: tc.mode,
				MoveSource: tc.move, ExcludeFolders: []string{"both", "localonly", "serveronly", "keep/inner"}}
			if err := pair.Normalize(); err != nil {
				t.Fatal(err)
			}
			var logs []string
			for range 2 { // the second run sees the first run's records
				if _, err := syncPair(context.Background(), pair, "PC1", c, db, manualSyncWithDeletes,
					func(l, m string) { logs = append(logs, l+": "+m) }); err != nil {
					t.Fatalf("sync: %v\nlogs: %v", err, logs)
				}
			}

			for p, want := range map[string]string{
				loc("both/l.txt"): "both local", srv("both/s.txt"): "both server", loc("both/deep/l.txt"): "both deep",
				loc("localonly/x.txt"): "local only", srv("serveronly/y.txt"): "server only",
				loc("keep/inner/l.txt"): "inner local", srv("keep/inner/s.txt"): "inner server",
			} {
				if got := read(p); got != want {
					t.Errorf("%s = %q, want %q\nlogs: %v", p, got, want, logs)
				}
			}
			for _, p := range []string{srv("both/l.txt"), loc("both/s.txt"), srv("both/deep"), srv("localonly"),
				loc("serveronly"), srv("keep/inner/l.txt"), loc("keep/inner/s.txt")} {
				if _, err := os.Stat(p); err == nil {
					t.Errorf("%s crossed over from an excluded folder\nlogs: %v", p, logs)
				}
			}
			for _, trash := range []string{loc(".fsync-trash"), srv(".fsync-trash")} {
				filepath.WalkDir(trash, func(p string, d fs.DirEntry, err error) error {
					rel := filepath.ToSlash(p)
					if err == nil && slices.ContainsFunc([]string{"/both/", "/localonly/", "/serveronly/", "/keep/inner/"},
						func(f string) bool { return strings.Contains(rel+"/", f) }) {
						t.Errorf("an excluded folder reached the trash: %s", p)
					}
					return nil
				})
			}
			for _, l := range logs {
				for _, f := range []string{" both/", " localonly/", " serveronly/", " keep/inner/"} {
					if strings.Contains(l, f) {
						t.Errorf("the sync touched an excluded folder: %s", l)
					}
				}
			}

			// The included folder still syncs the way the mode says.
			switch {
			case tc.direction == config.DirUpload:
				if read(srv("keep/l.txt")) != "keep local" {
					t.Errorf("upload did not send the included folder\nlogs: %v", logs)
				}
			case tc.direction == config.DirDownload:
				if read(loc("keep/s.txt")) != "keep server" {
					t.Errorf("download did not bring the included folder\nlogs: %v", logs)
				}
			default:
				if read(srv("keep/l.txt")) != "keep local" || read(loc("keep/s.txt")) != "keep server" {
					t.Errorf("two-way did not sync the included folder\nlogs: %v", logs)
				}
			}
		})
	}
}

// The folder tree lists the side files come from, and both sides when the
// sync can delete on the destination.
func TestTreeSidesPerMode(t *testing.T) {
	for _, tc := range []struct {
		direction, mode string
		local, server   bool
	}{
		{config.DirUpload, config.ModeCopy, true, false},
		{config.DirUpload, config.ModeUploadOnce, true, false},
		{config.DirUpload, "move", true, false},
		{config.DirUpload, config.ModeMirror, true, true},
		{config.DirDownload, config.ModeCopy, false, true},
		{config.DirDownload, "move", false, true},
		{config.DirDownload, config.ModeMirror, true, true},
		{config.DirTwoWay, "", true, true},
		{config.DirTwoWay, config.ModeCopy, true, true},
	} {
		local, server := TreeSides(config.Pair{Direction: tc.direction, OneWayMode: tc.mode})
		if local != tc.local || server != tc.server {
			t.Errorf("%s %s: local %v server %v, want %v %v", tc.direction, tc.mode, local, server, tc.local, tc.server)
		}
	}
}

func TestMergeSubfoldersKeepsOneRowPerFolder(t *testing.T) {
	local := []Subfolder{{Name: "b", Rel: "b", Link: true}, {Name: "Shared", Rel: "Shared"}}
	server := []Subfolder{{Name: "a", Rel: "a"}, {Name: "b", Rel: "b"}, {Name: "c", Rel: "c"}}
	got := mergeSubfolders(local, server)
	var names []string
	for _, row := range got {
		names = append(names, row.Name)
	}
	if strings.Join(names, ",") != "a,b,c,Shared" {
		t.Fatalf("rows %v", names)
	}
	if !got[1].Link {
		t.Error("a folder on both sides should keep the local row")
	}
}

// Without a server folder the tree still lists this computer, and with no
// folder at all it says so instead of listing nothing.
func TestListPairSubfoldersWithoutServerFolder(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "one"), 0o755)
	os.MkdirAll(filepath.Join(dir, "two"), 0o755)
	a := &App{}
	rows, err := a.ListPairSubfolders(context.Background(), config.Pair{Local: dir, Direction: config.DirTwoWay}, "")
	if err != nil || len(rows) != 2 || rows[0].Name != "one" {
		t.Fatalf("rows %+v, %v", rows, err)
	}
	if _, err := a.ListPairSubfolders(context.Background(), config.Pair{Local: dir, Direction: config.DirDownload}, ""); err == nil {
		t.Fatal("a download pair without a server folder has nothing to list")
	}
}
