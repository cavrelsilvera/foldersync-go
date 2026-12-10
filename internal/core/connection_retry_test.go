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

type countingWriterAt struct {
	*os.File
	after func(int) error
}

func (w countingWriterAt) WriteAt(p []byte, off int64) (int, error) {
	n, err := w.File.WriteAt(p, off)
	if err == nil {
		err = w.after(n)
	}
	return n, err
}

type hookedSFTPWriter struct {
	testSFTPFiles
	after func(int) error
}

func (h hookedSFTPWriter) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	w, err := h.testSFTPFiles.Filewrite(r)
	if err != nil {
		return nil, err
	}
	return countingWriterAt{w.(*os.File), h.after}, nil
}

type statVFSFiles struct {
	testSFTPFiles
	free *atomic.Int64
}

func (s statVFSFiles) StatVFS(*sftp.Request) (*sftp.StatVFS, error) {
	blocks := uint64(s.free.Load() / 4096)
	return &sftp.StatVFS{Bsize: 4096, Frsize: 4096, Blocks: 1 << 30, Bfree: blocks, Bavail: blocks}, nil
}

func openTestRoot(t *testing.T, dir string) testSFTPFiles {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return testSFTPFiles{root}
}

func writeLargeFiles(t *testing.T, e *env, count int) map[string][]byte {
	t.Helper()
	return writeFilesOfSize(t, e, count, 4*sshfs.PipelineThreshold+1234)
}

func writeFilesOfSize(t *testing.T, e *env, count, size int) map[string][]byte {
	t.Helper()
	files := make(map[string][]byte, count)
	for i := range count {
		rel := fmt.Sprintf("DOC_PRT.7z.%03d", i+1)
		data := bytes.Repeat([]byte{byte('a' + i)}, size)
		if err := os.WriteFile(e.locPath(rel), data, 0o644); err != nil {
			t.Fatal(err)
		}
		files[rel] = data
	}
	return files
}

func TestSFTPRunReconnectsAfterTheSessionDrops(t *testing.T) {
	prior := reconnectDelay
	reconnectDelay = 10 * time.Millisecond
	defer func() { reconnectDelay = prior }()
	e := newEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	remoteRoot := t.TempDir()
	files := openTestRoot(t, remoteRoot)
	var sessions atomic.Int32
	var dropped atomic.Bool
	address, fingerprint, attempts := startTestSFTPWithHandlers(t, remoteRoot, func(h *sftp.Handlers, conn net.Conn) {
		if sessions.Add(1) != 1 {
			return
		}
		var written atomic.Int64
		h.FilePut = hookedSFTPWriter{files, func(n int) error {
			// Drop the first session once one of the three files is past the
			// window that a resumed upload sends again.
			if written.Add(int64(n)) > 54*sshfs.PipelineThreshold && dropped.CompareAndSwap(false, true) {
				conn.Close()
			}
			return nil
		}}
	})
	client, err := sshfs.New(ctx, address, "test", "pass", fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	// Each file is longer than the 16 MiB a resumed upload sends again.
	want := writeFilesOfSize(t, e, 6, 20*sshfs.PipelineThreshold+1234)
	pair := config.Pair{ID: "reconnect", Local: e.local, Remote: "/", Transport: config.ProtocolSFTP, Direction: config.DirUpload, UploadFiles: 3}
	var mu sync.Mutex
	var log []string
	var monitor transferMonitor
	duplicate := watchDuplicateTransfers(&monitor)
	sum, err := syncPairWithMonitor(ctx, pair, "reconnect-test", client, e.db, manualSync, func(level, msg string) {
		mu.Lock()
		log = append(log, level+" "+msg)
		mu.Unlock()
	}, &monitor)
	if file := duplicate(); file != "" {
		t.Errorf("%s was listed as transferring twice at once", file)
	}
	text := strings.Join(log, "\n")
	if err != nil || sum.Errors != 0 || sum.Uploaded != len(want) || !dropped.Load() {
		t.Fatalf("sync after a dropped session: %+v, %v, dropped %v\n%s", sum, err, dropped.Load(), text)
	}
	if n := attempts.Load(); n != 2 {
		t.Errorf("signed in %d times, want one reconnect\n%s", n, text)
	}
	if !strings.Contains(text, "resuming upload of") {
		t.Errorf("no upload resumed its partial after the reconnect:\n%s", text)
	}
	if strings.Count(text, "reconnecting") != 1 || !strings.Contains(text, "reconnected to the SFTP server") {
		t.Errorf("the log does not show one reconnect:\n%s", text)
	}
	for rel, data := range want {
		got, err := os.ReadFile(filepath.Join(remoteRoot, rel))
		if err != nil || !bytes.Equal(got, data) {
			t.Errorf("%s on the server: %d bytes, want %d: %v", rel, len(got), len(data), err)
		}
	}
}

func TestSFTPRunStopsWhenTheSessionCannotBeRestored(t *testing.T) {
	prior := reconnectDelay
	reconnectDelay = 10 * time.Millisecond
	defer func() { reconnectDelay = prior }()
	e := newEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	remoteRoot := t.TempDir()
	files := openTestRoot(t, remoteRoot)
	address, fingerprint, attempts := startTestSFTPWithHandlers(t, remoteRoot, func(h *sftp.Handlers, conn net.Conn) {
		h.FilePut = hookedSFTPWriter{files, func(int) error {
			conn.Close()
			return nil
		}}
	})
	client, err := sshfs.New(ctx, address, "test", "pass", fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	writeLargeFiles(t, e, 10)
	pair := config.Pair{ID: "lost", Local: e.local, Remote: "/", Transport: config.ProtocolSFTP, Direction: config.DirUpload, UploadFiles: 2}
	var errorsLogged atomic.Int32
	sum, err := syncPair(ctx, pair, "lost-test", client, e.db, manualSync, func(level, msg string) {
		if level == "error" {
			errorsLogged.Add(1)
		}
	})
	if err == nil || !strings.Contains(err.Error(), "lost") || sum.Uploaded != 0 {
		t.Fatalf("a server that drops every session: %+v, %v", sum, err)
	}
	// One sign-in plus the bounded reconnects, never one per file and retry.
	if n := attempts.Load(); n > runReconnects+1 {
		t.Errorf("signed in %d times, want at most %d", n, runReconnects+1)
	}
	if n := errorsLogged.Load(); n > int32(pair.UploadFiles)+2 {
		t.Errorf("%d file errors for one lost connection", n)
	}
}

func TestSFTPOutOfSpaceGivesOneErrorAndStopsUploads(t *testing.T) {
	for _, tc := range []struct {
		name      string
		free      int64
		failWrite bool
	}{
		{"checked before upload", sshfs.PipelineThreshold, false},
		{"write fails", 1 << 40, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			remoteRoot := t.TempDir()
			files := openTestRoot(t, remoteRoot)
			free := &atomic.Int64{}
			free.Store(tc.free)
			address, fingerprint, _ := startTestSFTPWithHandlers(t, remoteRoot, func(h *sftp.Handlers, _ net.Conn) {
				h.FileCmd = statVFSFiles{files, free}
				if tc.failWrite {
					h.FilePut = hookedSFTPWriter{files, func(int) error {
						free.Store(0)
						return sftp.ErrSSHFxFailure
					}}
				}
			})
			client, err := sshfs.New(ctx, address, "test", "pass", fingerprint)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			want := writeLargeFiles(t, e, 5)
			pair := config.Pair{ID: "full", Local: e.local, Remote: "/", Transport: config.ProtocolSFTP, Direction: config.DirUpload, UploadFiles: 2}
			var mu sync.Mutex
			var errs, infos []string
			sum, err := syncPair(ctx, pair, "full-test", client, e.db, manualSync, func(level, msg string) {
				mu.Lock()
				defer mu.Unlock()
				if level == "error" {
					errs = append(errs, msg)
				} else {
					infos = append(infos, msg)
				}
			})
			if err != nil || sum.Errors != 1 || sum.Uploaded != 0 || len(errs) != 1 || !strings.Contains(errs[0], "the server is out of space") {
				t.Fatalf("out of space: %+v, %v, errors %q", sum, err, errs)
			}
			if !strings.Contains(strings.Join(infos, "\n"), fmt.Sprintf("%d more uploads stopped or did not start", len(want)-1)) {
				t.Errorf("no note about the stopped uploads: %q", infos)
			}
		})
	}
}

// watchDuplicateTransfers samples the active transfers until the returned
// function is called, and reports a file that was active twice at once.
func watchDuplicateTransfers(m *transferMonitor) func() string {
	stop := make(chan struct{})
	found := make(chan string, 1)
	go func() {
		for {
			seen := map[string]bool{}
			for _, v := range m.snapshot() {
				if v.Finished.IsZero() {
					if seen[v.File] {
						found <- v.File
						return
					}
					seen[v.File] = true
				}
			}
			select {
			case <-stop:
				found <- ""
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	return func() string {
		close(stop)
		return <-found
	}
}
