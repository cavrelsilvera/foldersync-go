package core

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/store"
)

// With Include files in the top folder off, files directly in the pair folder
// stay as they are on both sides in every direction and mode, while ticked
// subfolders sync. Unticked folders and Ignore matches are never deleted by a
// mirror or two-way run, while other files the source lacks still are.
func TestRootFilesLeftAloneInEveryMode(t *testing.T) {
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

			write(loc("root-local.txt"), "root local")
			write(srv("root-server.txt"), "root server")
			write(loc("root-both.txt"), "root both local")
			write(srv("root-both.txt"), "root both server")
			write(loc("keep/l.txt"), "keep local")
			write(srv("keep/s.txt"), "keep server")
			write(loc("keep/local.bak"), "ignored local")   // Ignore match
			write(srv("keep/server.bak"), "ignored server") //
			write(loc("skip/l.txt"), "unticked local")      // unticked folder
			write(srv("skip/s.txt"), "unticked server")     //

			db, err := store.Open(filepath.Join(t.TempDir(), "state.db"), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			pair := config.Pair{ID: "p1", Local: local, Remote: "/data/sync", Direction: tc.direction, OneWayMode: tc.mode,
				MoveSource: tc.move, SkipRootFiles: true, Ignore: []string{"*.bak"}, ExcludeFolders: []string{"skip"}}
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
				loc("root-local.txt"): "root local", srv("root-server.txt"): "root server",
				loc("root-both.txt"): "root both local", srv("root-both.txt"): "root both server",
				loc("keep/local.bak"): "ignored local", srv("keep/server.bak"): "ignored server",
				loc("skip/l.txt"): "unticked local", srv("skip/s.txt"): "unticked server",
			} {
				if got := read(p); got != want {
					t.Errorf("%s = %q, want %q\nlogs: %v", p, got, want, logs)
				}
			}
			for _, p := range []string{srv("root-local.txt"), loc("root-server.txt"), srv("keep/local.bak"),
				loc("keep/server.bak"), srv("skip/l.txt"), loc("skip/s.txt")} {
				if _, err := os.Stat(p); err == nil {
					t.Errorf("%s crossed over\nlogs: %v", p, logs)
				}
			}
			for _, trash := range []string{loc(".fsync-trash"), srv(".fsync-trash")} {
				filepath.WalkDir(trash, func(p string, d fs.DirEntry, err error) error {
					if err == nil && !d.IsDir() && (strings.HasPrefix(d.Name(), "root-") || strings.HasSuffix(d.Name(), ".bak") ||
						strings.Contains(filepath.ToSlash(p), "/skip/")) {
						t.Errorf("a file outside the selection reached the trash: %s", p)
					}
					return nil
				})
			}

			// The ticked subfolder still syncs the way the mode says, mirror
			// deletes included.
			switch {
			case tc.direction == config.DirUpload:
				if read(srv("keep/l.txt")) != "keep local" {
					t.Errorf("upload did not send keep/l.txt\nlogs: %v", logs)
				}
				if tc.mode == config.ModeMirror && read(srv("keep/s.txt")) != "<missing>" {
					t.Errorf("upload mirror kept keep/s.txt, which this computer lacks\nlogs: %v", logs)
				}
			case tc.direction == config.DirDownload:
				if read(loc("keep/s.txt")) != "keep server" {
					t.Errorf("download did not bring keep/s.txt\nlogs: %v", logs)
				}
				if tc.mode == config.ModeMirror && read(loc("keep/l.txt")) != "<missing>" {
					t.Errorf("download mirror kept keep/l.txt, which the server lacks\nlogs: %v", logs)
				}
			default:
				if read(srv("keep/l.txt")) != "keep local" || read(loc("keep/s.txt")) != "keep server" {
					t.Errorf("two-way did not sync keep\nlogs: %v", logs)
				}
			}
		})
	}
}

// A root file synced while the box was on is not deleted on the other side
// when it is removed here after the box is turned off.
func TestRootFilesOffKeepsSyncedCopy(t *testing.T) {
	local, server := t.TempDir(), t.TempDir()
	c := dirRemote{root: server}
	srvFile := filepath.Join(server, "data", "sync", "shared.txt")
	if err := os.WriteFile(filepath.Join(local, "shared.txt"), []byte("shared"), 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "state.db"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pair := config.Pair{ID: "p1", Local: local, Remote: "/data/sync", Direction: config.DirTwoWay}
	if err := pair.Normalize(); err != nil {
		t.Fatal(err)
	}
	run := func() {
		t.Helper()
		if _, err := syncPair(context.Background(), pair, "PC1", c, db, manualSyncWithDeletes, func(string, string) {}); err != nil {
			t.Fatal(err)
		}
	}
	run()
	if _, err := os.Stat(srvFile); err != nil {
		t.Fatalf("first run did not upload: %v", err)
	}
	os.Remove(filepath.Join(local, "shared.txt"))
	pair.SkipRootFiles = true
	run()
	if _, err := os.Stat(srvFile); err != nil {
		t.Fatalf("the server copy was deleted with the top-folder files off: %v", err)
	}
}

func TestRootFilesAndSubfoldersBothOffRejected(t *testing.T) {
	p := config.Pair{Local: t.TempDir(), Remote: "/x", Direction: config.DirUpload, SkipSubfolders: true, SkipRootFiles: true}
	if err := p.Normalize(); err == nil {
		t.Fatal("a pair with nothing to sync was accepted")
	}
}

func TestWhyLeftOutRootFile(t *testing.T) {
	p := config.Pair{SkipRootFiles: true}
	if why, _ := WhyLeftOut(p, "a.txt"); why != "Include files in the top folder is off" {
		t.Errorf("a.txt: %q", why)
	}
	if why, _ := WhyLeftOut(p, "docs/a.txt"); why != "" {
		t.Errorf("docs/a.txt: %q", why)
	}
}
