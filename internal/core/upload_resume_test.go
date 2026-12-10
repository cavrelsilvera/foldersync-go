package core

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"

	"foldersync/internal/config"
	"foldersync/internal/sshfs"
)

// writeOnceSFTP creates and writes new files but refuses to reopen existing
// ones, to rename onto them, or (optionally) to remove them.
type writeOnceSFTP struct {
	testSFTPFiles
	reopens       *atomic.Int32
	refuseRemove  bool
	refuseReplace bool
	allowReopen   bool
}

func (w writeOnceSFTP) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	if !r.Pflags().Creat && !w.allowReopen {
		w.reopens.Add(1)
		return nil, sftp.ErrSSHFxPermissionDenied
	}
	return w.testSFTPFiles.Filewrite(r)
}

func (w writeOnceSFTP) Filecmd(r *sftp.Request) error {
	if (r.Method == "Remove" || r.Method == "Rmdir") && w.refuseRemove {
		return sftp.ErrSSHFxPermissionDenied
	}
	return w.testSFTPFiles.Filecmd(r)
}

func (w writeOnceSFTP) PosixRename(r *sftp.Request) error {
	if _, err := w.root.Lstat(testSFTPPath(r.Target)); err == nil && w.refuseReplace {
		return sftp.ErrSSHFxPermissionDenied
	}
	return w.testSFTPFiles.PosixRename(r)
}

func startWriteOnceSFTP(t *testing.T, ctx context.Context, server writeOnceSFTP, remoteRoot string) *sshfs.Client {
	t.Helper()
	address, fingerprint, _ := startTestSFTPWithHandlers(t, remoteRoot, func(h *sftp.Handlers, _ net.Conn) {
		h.FilePut, h.FileCmd = server, server
	})
	client, err := sshfs.New(ctx, address, "test", "pass", fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func TestSFTPRefusedResumeStartsAFreshPartialAndRemembersIt(t *testing.T) {
	for _, refuseRemove := range []bool{false, true} {
		t.Run(fmt.Sprintf("refuse remove %v", refuseRemove), func(t *testing.T) {
			e := newEnv(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			remoteRoot := t.TempDir()
			server := writeOnceSFTP{testSFTPFiles: openTestRoot(t, remoteRoot), reopens: &atomic.Int32{}, refuseRemove: refuseRemove}
			client := startWriteOnceSFTP(t, ctx, server, remoteRoot)
			want := writeLargeFiles(t, e, 2)
			pair := config.Pair{ID: "write-once", Local: e.local, Remote: "/", Transport: config.ProtocolSFTP, Direction: config.DirUpload, UploadFiles: 2}

			// A partial left by a run that lost its connection.
			rel := "DOC_PRT.7z.001"
			fi, err := os.Stat(e.locPath(rel))
			if err != nil {
				t.Fatal(err)
			}
			r := run{machine: "test", pair: pair, resume: client}
			r.resumeOwner = r.partialOwner()
			leftover := filepath.Join(remoteRoot, r.resumeName("upload-window512k-v1", rel, fmt.Sprintf("%d:%d", fi.Size(), fi.ModTime().UnixNano())))
			if err := os.WriteFile(leftover, want[rel][:sshfs.PipelineThreshold], 0o600); err != nil {
				t.Fatal(err)
			}
			// The run adopts the older partial under the current name first.
			adopted := filepath.Join(remoteRoot, r.resumeName(uploadPartialKind, rel, fmt.Sprintf("%d:%d", fi.Size(), fi.ModTime().UnixNano())))

			var refused atomic.Int32
			opts := runOptions{uploadResumeRefused: func() { refused.Add(1) }}
			var mu sync.Mutex
			var log []string
			logf := func(level, msg string) {
				mu.Lock()
				log = append(log, level+" "+msg)
				mu.Unlock()
			}
			sum, err := syncPairWithOptions(ctx, pair, "test", client, e.db, manualSync, logf, nil, opts)
			text := strings.Join(log, "\n")
			if err != nil || sum.Errors != 0 || sum.Uploaded != len(want) {
				t.Fatalf("upload to a write-once server: %+v, %v\n%s", sum, err, text)
			}
			if refused.Load() != 1 || !strings.Contains(text, "started DOC_PRT.7z.001 again from the beginning") ||
				!strings.Contains(text, "SSH_FX_PERMISSION_DENIED") {
				t.Errorf("the refusal was not reported and remembered once (%d):\n%s", refused.Load(), text)
			}
			for rel, data := range want {
				got, err := os.ReadFile(filepath.Join(remoteRoot, rel))
				if err != nil || !bytes.Equal(got, data) {
					t.Errorf("%s on the server: %d bytes, want %d: %v", rel, len(got), len(data), err)
				}
			}
			_, statErr := os.Stat(adopted)
			if refuseRemove != (statErr == nil) || exists(leftover) {
				t.Errorf("leftover partial after the run: %v (remove refused %v)", statErr, refuseRemove)
			}
			if refuseRemove && strings.Count(text, "could not delete") != 1 {
				t.Errorf("want one note about the partial that could not be deleted:\n%s", text)
			}

			// With the setting saved, later uploads do not try to reopen.
			server.reopens.Store(0)
			for rel := range want {
				e.write(e.locPath(rel), "changed "+rel)
			}
			opts.noUploadResume = true
			sum, err = syncPairWithOptions(ctx, pair, "test", client, e.db, manualSync, logf, nil, opts)
			if err != nil || sum.Errors != 0 || sum.Uploaded != len(want) || server.reopens.Load() != 0 {
				t.Fatalf("upload with resume off: %+v, %v, %d reopens\n%s", sum, err, server.reopens.Load(), strings.Join(log, "\n"))
			}
		})
	}
}

func TestSFTPReplacesAFileWhenRenameOntoItIsRefused(t *testing.T) {
	for _, refuseRemove := range []bool{false, true} {
		t.Run(fmt.Sprintf("refuse remove %v", refuseRemove), func(t *testing.T) {
			e := newEnv(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			remoteRoot := t.TempDir()
			server := writeOnceSFTP{testSFTPFiles: openTestRoot(t, remoteRoot), reopens: &atomic.Int32{}, refuseReplace: true, refuseRemove: refuseRemove}
			client := startWriteOnceSFTP(t, ctx, server, remoteRoot)
			pair := config.Pair{ID: "replace", Local: e.local, Remote: "/", Transport: config.ProtocolSFTP, Direction: config.DirUpload}
			e.write(e.locPath("report.txt"), "first")
			var errs []string
			logf := func(level, msg string) {
				if level == "error" {
					errs = append(errs, msg)
				}
			}
			if sum, err := syncPair(ctx, pair, "test", client, e.db, manualSync, logf); err != nil || sum.Uploaded != 1 {
				t.Fatalf("first upload: %+v, %v, %q", sum, err, errs)
			}
			e.write(e.locPath("report.txt"), "second version")
			sum, err := syncPair(ctx, pair, "test", client, e.db, manualSync, logf)
			got, _ := os.ReadFile(filepath.Join(remoteRoot, "report.txt"))
			if !refuseRemove {
				if err != nil || sum.Errors != 0 || sum.Uploaded != 1 || string(got) != "second version" {
					t.Fatalf("replace after a refused rename: %+v, %v, %q, %q", sum, err, got, errs)
				}
				return
			}
			if err != nil || sum.Errors != 1 || len(errs) != 1 || !strings.Contains(errs[0], "refused to replace") ||
				!strings.Contains(errs[0], "SSH_FX_PERMISSION_DENIED") || string(got) != "first" {
				t.Fatalf("refused replace and remove: %+v, %v, %q, %q", sum, err, got, errs)
			}
		})
	}
}

type openHandleCounter struct {
	*os.File
	open *atomic.Int32
}

func (h openHandleCounter) Close() error {
	h.open.Add(-1)
	return h.File.Close()
}

type countingSFTPWriter struct {
	testSFTPFiles
	open, peak *atomic.Int32
}

func (c countingSFTPWriter) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	w, err := c.testSFTPFiles.Filewrite(r)
	if err != nil {
		return nil, err
	}
	n := c.open.Add(1)
	for peak := c.peak.Load(); n > peak && !c.peak.CompareAndSwap(peak, n); peak = c.peak.Load() {
	}
	return openHandleCounter{w.(*os.File), c.open}, nil
}

func TestSFTPServerSeesNoMoreOpenUploadsThanThePairLimit(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	remoteRoot := t.TempDir()
	files := openTestRoot(t, remoteRoot)
	writer := countingSFTPWriter{files, &atomic.Int32{}, &atomic.Int32{}}
	address, fingerprint, _ := startTestSFTPWithHandlers(t, remoteRoot, func(h *sftp.Handlers, _ net.Conn) { h.FilePut = writer })
	client, err := sshfs.New(ctx, address, "test", "pass", fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	want := writeLargeFiles(t, e, 9)
	pair := config.Pair{ID: "limit", Local: e.local, Remote: "/", Transport: config.ProtocolSFTP, Direction: config.DirUpload, UploadFiles: 3}
	sum, err := syncPair(ctx, pair, "test", client, e.db, manualSync, func(_, _ string) {})
	if err != nil || sum.Errors != 0 || sum.Uploaded != len(want) {
		t.Fatalf("uploads: %+v, %v", sum, err)
	}
	if peak := writer.peak.Load(); peak > 3 || peak < 2 {
		t.Errorf("the server saw %d upload files open at once, want at most the pair limit of 3", peak)
	}
	if writer.open.Load() != 0 {
		t.Errorf("%d upload files were left open on the server", writer.open.Load())
	}
}

func TestSFTPTestConnectionProbesUploadResume(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		server                  func(files testSFTPFiles) (sftp.FileWriter, sftp.FileCmder)
		checked, allowed        bool
		leftover                bool
		wantState, wantText     string
		savedBefore, savedAfter bool
	}{
		{"reopen allowed", func(f testSFTPFiles) (sftp.FileWriter, sftp.FileCmder) { return f, f },
			true, true, false, "on", "Upload resume: On", true, false},
		{"reopen refused", func(f testSFTPFiles) (sftp.FileWriter, sftp.FileCmder) {
			w := writeOnceSFTP{testSFTPFiles: f, reopens: &atomic.Int32{}}
			return w, w
		}, true, false, false, "off", "doesn't allow reopening files (the server answered SSH_FX_PERMISSION_DENIED (3))", false, true},
		{"create refused", func(f testSFTPFiles) (sftp.FileWriter, sftp.FileCmder) { return deniedSFTPWriter{}, f },
			false, false, false, "", "couldn't check it", true, true},
		{"delete refused", func(f testSFTPFiles) (sftp.FileWriter, sftp.FileCmder) {
			w := writeOnceSFTP{testSFTPFiles: f, reopens: &atomic.Int32{}, allowReopen: true, refuseRemove: true}
			return w, w
		}, true, true, true, "on", "would not delete the test file /.fsync-probe-", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			remoteRoot := t.TempDir()
			put, cmd := tc.server(openTestRoot(t, remoteRoot))
			address, fingerprint, _ := startTestSFTPWithHandlers(t, remoteRoot, func(h *sftp.Handlers, _ net.Conn) {
				h.FilePut, h.FileCmd = put, cmd
			})
			client, err := sshfs.New(ctx, address, "test", "pass", fingerprint)
			if err != nil {
				t.Fatal(err)
			}
			probe := client.ProbeUploadResume()
			client.Close()
			if probe.Checked != tc.checked || probe.Allowed != tc.allowed || (probe.Leftover != "") != tc.leftover {
				t.Fatalf("probe: %+v", probe)
			}
			leftovers, _ := filepath.Glob(filepath.Join(remoteRoot, ".fsync-probe-*"))
			wantLeft := 0
			if tc.leftover {
				wantLeft = 1
			}
			if len(leftovers) != wantLeft {
				t.Errorf("probe files left on the server: %v", leftovers)
			}

			app, err := Open(t.TempDir(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer app.Close()
			server := config.SFTPServer{Address: "files.example.com:22", Username: "u", NoUploadResume: tc.savedBefore}
			if err := app.cfg.Update(func(cfg *config.Config) error {
				cfg.Connections = append(cfg.Connections, config.Connection{ID: "c1", Name: "drop", Protocol: config.ProtocolSFTP, SFTP: server})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			state, text := app.noteResumeProbe("c1", server, probe)
			if state != tc.wantState || !strings.Contains(text, tc.wantText) {
				t.Errorf("result %q, %q", state, text)
			}
			saved, _ := findConnection(app.cfg.Get(), config.ProtocolSFTP, "c1")
			if saved.SFTP.NoUploadResume != tc.savedAfter {
				t.Errorf("saved upload resume off = %v, want %v", saved.SFTP.NoUploadResume, tc.savedAfter)
			}
		})
	}
}

func TestSFTPRunChecksUploadResumeBeforeUploading(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	remoteRoot := t.TempDir()
	server := writeOnceSFTP{testSFTPFiles: openTestRoot(t, remoteRoot), reopens: &atomic.Int32{}}
	client := startWriteOnceSFTP(t, ctx, server, remoteRoot)
	app, err := Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	pair := config.Pair{ID: "p", Name: "upload", Remote: "/", Transport: config.ProtocolSFTP, Direction: config.DirUpload, ConnectionID: "c"}
	var refused atomic.Int32
	opts := runOptions{uploadResumeRefused: func() { refused.Add(1) }}
	app.probeUploadResume(client, pair, &opts)
	if !opts.noUploadResume || refused.Load() != 1 || server.reopens.Load() != 1 {
		t.Fatalf("a write-once server was not detected before the uploads: %+v, saved %d, reopens %d", opts, refused.Load(), server.reopens.Load())
	}
	if entries, _ := os.ReadDir(remoteRoot); len(entries) != 0 {
		t.Errorf("the check left %d files on the server", len(entries))
	}
	again := runOptions{}
	app.probeUploadResume(client, pair, &again)
	if server.reopens.Load() != 1 {
		t.Error("the server was checked twice in one app run")
	}
}
