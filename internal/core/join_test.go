package core

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"

	"foldersync/internal/config"
	"foldersync/internal/sshfs"
)

// A file that appears while uploads run joins the running sync: it is
// listed as queued at once and uploaded before the run ends.
func TestLocalFileAddedDuringASyncJoinsIt(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	remoteRoot := t.TempDir()
	files := openTestRoot(t, remoteRoot)
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	address, fingerprint, _ := startTestSFTPWithHandlers(t, remoteRoot, func(h *sftp.Handlers, _ net.Conn) {
		h.FilePut = hookedSFTPWriter{files, func(int) error {
			once.Do(func() { close(started) })
			<-release
			return nil
		}}
	})
	client, err := sshfs.New(ctx, address, "test", "pass", fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	want := writeLargeFiles(t, e, 2)
	pair := config.Pair{ID: "join", Name: "join", Local: e.local, Remote: "/", Transport: config.ProtocolSFTP, Direction: config.DirUpload, UploadFiles: 2}
	join := make(chan struct{}, 1)
	var monitor transferMonitor
	type result struct {
		sum Summary
		err error
	}
	done := make(chan result, 1)
	go func() {
		sum, err := syncPairWithOptions(ctx, pair, "join-test", client, e.db, manualSync, func(string, string) {}, &monitor, runOptions{join: join})
		done <- result{sum, err}
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the uploads did not start")
	}
	e.write(e.locPath("late.txt"), "added while the sync ran")
	join <- struct{}{}
	queued := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && !queued; time.Sleep(10 * time.Millisecond) {
		for _, v := range monitor.snapshot() {
			queued = queued || (v.File == "late.txt" && v.Queued)
		}
	}
	if !queued {
		t.Error("the new file was not listed as queued while the run was busy")
	}
	close(release)
	res := <-done
	if res.err != nil || res.sum.Errors != 0 || res.sum.Uploaded != len(want)+1 {
		t.Fatalf("run: %+v, %v", res.sum, res.err)
	}
	if got, err := os.ReadFile(filepath.Join(remoteRoot, "late.txt")); err != nil || string(got) != "added while the sync ran" {
		t.Errorf("late.txt on the server: %q, %v", got, err)
	}
	for _, v := range monitor.snapshot() {
		if v.Queued {
			t.Errorf("%s is still listed as queued after the run", v.File)
		}
	}
}

// Files that arrive one by one while a single upload runs do not wait for
// it: the run keeps the pair's upload slots open for them.
func TestFilesThatJoinARunningSyncUploadSideBySide(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	remoteRoot := t.TempDir()
	files := openTestRoot(t, remoteRoot)
	release := make(chan struct{})
	address, fingerprint, _ := startTestSFTPWithHandlers(t, remoteRoot, func(h *sftp.Handlers, _ net.Conn) {
		h.FilePut = hookedSFTPWriter{files, func(int) error {
			<-release
			return nil
		}}
	})
	client, err := sshfs.New(ctx, address, "test", "pass", fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	writeLargeFiles(t, e, 1)
	pair := config.Pair{ID: "side", Name: "side", Local: e.local, Remote: "/", Transport: config.ProtocolSFTP, Direction: config.DirUpload, UploadFiles: 4}
	join := make(chan struct{}, 1)
	var monitor transferMonitor
	type result struct {
		sum Summary
		err error
	}
	done := make(chan result, 1)
	go func() {
		sum, err := syncPairWithOptions(ctx, pair, "side-test", client, e.db, manualSync, func(string, string) {}, &monitor, runOptions{join: join})
		done <- result{sum, err}
	}()
	active := func() int {
		n := 0
		for _, v := range monitor.snapshot() {
			if !v.Queued && v.Finished.IsZero() {
				n++
			}
		}
		return n
	}
	wait := func(want int) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if active() >= want {
				return
			}
		}
		close(release)
		t.Fatalf("%d uploads ran at once, want %d", active(), want)
	}
	wait(1)
	// Each file arrives alone, after the one before it has started.
	for i, name := range []string{"late-1.bin", "late-2.bin", "late-3.bin"} {
		e.write(e.locPath(name), string(bytes.Repeat([]byte{byte('k' + i)}, 2*sshfs.PipelineThreshold)))
		join <- struct{}{}
		wait(i + 2)
	}
	close(release)
	res := <-done
	if res.err != nil || res.sum.Errors != 0 || res.sum.Uploaded != 4 {
		t.Fatalf("run: %+v, %v", res.sum, res.err)
	}
}

// A pair on Automatic sends small files several at once. Large files start
// one at a time, because nothing has shown yet that a second one helps.
func TestAutomaticRunsSmallFilesTogetherAndLargeFilesInTurn(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	remoteRoot := t.TempDir()
	files := openTestRoot(t, remoteRoot)
	release := make(chan struct{})
	address, fingerprint, _ := startTestSFTPWithHandlers(t, remoteRoot, func(h *sftp.Handlers, _ net.Conn) {
		h.FilePut = hookedSFTPWriter{files, func(int) error {
			<-release
			return nil
		}}
	})
	client, err := sshfs.New(ctx, address, "test", "pass", fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	writeLargeFiles(t, e, 1)
	pair := config.Pair{ID: "auto", Name: "auto", Local: e.local, Remote: "/", Transport: config.ProtocolSFTP, Direction: config.DirUpload}
	join := make(chan struct{}, 1)
	var monitor transferMonitor
	type result struct {
		sum Summary
		err error
	}
	done := make(chan result, 1)
	go func() {
		sum, err := syncPairWithOptions(ctx, pair, "auto-test", client, e.db, manualSync, func(string, string) {}, &monitor, runOptions{join: join})
		done <- result{sum, err}
	}()
	active := func() int {
		n := 0
		for _, v := range monitor.snapshot() {
			if !v.Queued && v.Finished.IsZero() {
				n++
			}
		}
		return n
	}
	wait := func(want int) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if active() >= want {
				return
			}
		}
		close(release)
		t.Fatalf("%d uploads ran at once, want %d", active(), want)
	}
	wait(1)
	for i := range 5 {
		e.write(e.locPath(fmt.Sprintf("small-%d.txt", i)), "small")
	}
	join <- struct{}{}
	wait(6) // the large file and five small ones
	e.write(e.locPath("large-2.bin"), string(bytes.Repeat([]byte{'z'}, 2*sshfs.PipelineThreshold)))
	join <- struct{}{}
	time.Sleep(300 * time.Millisecond)
	if n := active(); n != 6 {
		t.Errorf("%d uploads ran at once, want 6: the second large file waits its turn", n)
	}
	close(release)
	res := <-done
	if res.err != nil || res.sum.Errors != 0 || res.sum.Uploaded != 7 {
		t.Fatalf("run: %+v, %v", res.sum, res.err)
	}
}
