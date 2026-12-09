package core

import (
	"context"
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
