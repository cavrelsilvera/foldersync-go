package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/sshfs"
)

// uploadReplay is the window an upload sends again before the end of a partial.
const uploadReplay = 16 << 20
const interruptionOffset = 17<<20 + 96<<10

type interruptedReader struct{ io.Reader }

func (r interruptedReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err == io.EOF {
		err = errors.New("test transfer interrupted")
	}
	return n, err
}

type interruptedSource struct {
	io.Reader
	io.Seeker
}

type interruptedBody struct {
	io.Reader
	io.Closer
}

type transferProbe struct {
	*sshfs.Client
	interrupt       bool
	uploadAt, getAt int64
}

func (p *transferProbe) PutPartial(ctx context.Context, name string, source io.ReadSeeker, size int64, date time.Time, report func(int64)) (int64, error) {
	if p.interrupt {
		source = interruptedSource{interruptedReader{io.LimitReader(source, interruptionOffset)}, source}
	}
	offset, err := p.Client.PutPartial(ctx, name, source, size, date, report)
	p.uploadAt = offset
	return offset, err
}

func (p *transferProbe) GetFrom(ctx context.Context, name string, offset int64) (io.ReadCloser, int64, error) {
	p.getAt = offset
	body, size, err := p.Client.GetFrom(ctx, name, offset)
	if err == nil && p.interrupt {
		body = interruptedBody{interruptedReader{io.LimitReader(body, interruptionOffset)}, body}
	}
	return body, size, err
}

func TestSFTPTransfersResumeAfterReconnecting(t *testing.T) {
	t.Run("unchanged source resumes", func(t *testing.T) { checkResumedTransfers(t, false) })
	t.Run("changed source starts over", func(t *testing.T) { checkResumedTransfers(t, true) })
}

func checkResumedTransfers(t *testing.T, changeSource bool) {
	t.Helper()
	e := newEnv(t)
	ctx := context.Background()
	address, fingerprint, root, _ := startTestSFTP(t)
	pair := config.Pair{ID: "resume", Local: e.local, Remote: "/", Transport: config.ProtocolSFTP, Direction: config.DirTwoWay}
	local := e.locPath("upload.bin")
	nas := filepath.Join(root, "download.bin")
	upload := bytes.Repeat([]byte("local upload\n"), 1_500_000)
	download := bytes.Repeat([]byte("NAS download\n"), 1_500_000)
	date := time.Date(2020, 4, 7, 12, 30, 5, 0, time.UTC)
	for name, data := range map[string][]byte{local: upload, nas: download} {
		if err := os.WriteFile(name, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(name, date, date); err != nil {
			t.Fatal(err)
		}
	}
	var monitor transferMonitor
	run := func(interrupt bool) (Summary, *transferProbe) {
		t.Helper()
		client, err := sshfs.New(ctx, address, "test", "pass", fingerprint)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		probe := &transferProbe{Client: client, interrupt: interrupt}
		sum, err := syncPairWithMonitor(ctx, pair, "resume-test", probe, e.db, automaticSync, func(_, _ string) {}, &monitor)
		if err != nil {
			t.Fatal(err)
		}
		return sum, probe
	}
	nasFinal := filepath.Join(root, "upload.bin")
	localFinal := e.locPath("download.bin")
	first, _ := run(true)
	if first.Errors != 2 || first.Uploaded != 0 || first.Downloaded != 0 || exists(nasFinal) || exists(localFinal) {
		t.Fatalf("interrupted files became visible or succeeded: %+v", first)
	}
	// A download continues at the end of its partial. An upload sends the
	// last window again, because its packets can arrive out of order.
	expectedOffset, expectedUpload := int64(interruptionOffset), int64(interruptionOffset-uploadReplay)
	if changeSource {
		expectedOffset, expectedUpload = 0, 0
		date = date.Add(time.Second)
		upload[0], download[0] = 'X', 'Y'
		for name, data := range map[string][]byte{local: upload, nas: download} {
			if err := os.WriteFile(name, data, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(name, date, date); err != nil {
				t.Fatal(err)
			}
		}
	}
	second, probe := run(false)
	if second.Errors != 0 || second.Uploaded != 1 || second.Downloaded != 1 || probe.uploadAt != expectedUpload || probe.getAt != expectedOffset {
		t.Fatalf("did not resume at saved offsets: %+v, upload %d, download %d", second, probe.uploadAt, probe.getAt)
	}
	views := monitor.snapshot()
	if len(views) != 4 {
		t.Fatalf("expected recent transfers for both attempts: %+v", views)
	}
	for _, view := range views[:2] {
		resumed := expectedOffset
		if view.Upload {
			resumed = expectedUpload
		}
		if view.ResumeBytes != resumed || view.Bytes != view.Size || view.Finished.IsZero() || view.Error != "" {
			t.Fatalf("monitor reported the wrong progress or resume offset: %+v", view)
		}
	}
	for name, expected := range map[string][]byte{nasFinal: upload, localFinal: download} {
		got, err := os.ReadFile(name)
		if err != nil || !bytes.Equal(got, expected) {
			t.Fatalf("file %s: got %d bytes, expected %d: %v", name, len(got), len(expected), err)
		}
		info, err := os.Stat(name)
		if err != nil || !info.ModTime().Equal(date) {
			t.Fatalf("file %s did not preserve the modified date: %v, %v", name, info, err)
		}
	}
}

type uploadConcurrencyProbe struct {
	*sshfs.Client
	active, peak atomic.Int32
	gate         chan struct{}
	ready        sync.Once
}

func (p *uploadConcurrencyProbe) PutPartial(ctx context.Context, name string, source io.ReadSeeker, size int64, date time.Time, report func(int64)) (int64, error) {
	active := p.active.Add(1)
	defer p.active.Add(-1)
	for peak := p.peak.Load(); active > peak; peak = p.peak.Load() {
		if p.peak.CompareAndSwap(peak, active) {
			break
		}
	}
	if active == config.MaxUploadFiles {
		p.ready.Do(func() { close(p.gate) })
	}
	select {
	case <-p.gate:
		return p.Client.PutPartial(ctx, name, source, size, date, report)
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func TestSFTPParallelUploadsRespectPairLimit(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	address, fingerprint, _, _ := startTestSFTP(t)
	client, err := sshfs.New(ctx, address, "test", "pass", fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	probe := &uploadConcurrencyProbe{Client: client, gate: make(chan struct{})}
	pair := config.Pair{ID: "parallel", Local: e.local, Remote: "/", Transport: config.ProtocolSFTP, Direction: config.DirUpload, UploadFiles: config.MaxUploadFiles}
	files := config.MaxUploadFiles + 3
	for i := range files {
		e.write(e.locPath(fmt.Sprintf("dir%d/%d.txt", i%2, i)), "test upload")
	}
	sum, err := syncPair(ctx, pair, "parallel-test", probe, e.db, manualSync, func(_, _ string) {})
	if err != nil || sum.Errors != 0 || sum.Uploaded != files || probe.peak.Load() != config.MaxUploadFiles {
		t.Fatalf("uploaded with peak %d: %+v, %v", probe.peak.Load(), sum, err)
	}
}

type downloadConcurrencyProbe struct {
	*sshfs.Client
	active, peak atomic.Int32
	ready        chan struct{}
	release      chan struct{}
	once         sync.Once
}

func (p *downloadConcurrencyProbe) GetFrom(ctx context.Context, name string, offset int64) (io.ReadCloser, int64, error) {
	active := p.active.Add(1)
	defer p.active.Add(-1)
	for peak := p.peak.Load(); active > peak; peak = p.peak.Load() {
		if p.peak.CompareAndSwap(peak, active) {
			break
		}
	}
	if active == config.MaxTransferFiles {
		p.once.Do(func() { close(p.ready) })
	}
	select {
	case <-p.release:
		return p.Client.GetFrom(ctx, name, offset)
	case <-ctx.Done():
		return nil, 0, ctx.Err()
	}
}

func TestSFTPParallelDownloadsReportActiveFilesAndKeepDates(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	address, fingerprint, root, _ := startTestSFTP(t)
	client, err := sshfs.New(ctx, address, "test", "pass", fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	probe := &downloadConcurrencyProbe{Client: client, ready: make(chan struct{}), release: make(chan struct{})}
	pair := config.Pair{ID: "parallel-download", Local: e.local, Remote: "/", Transport: config.ProtocolSFTP, Direction: config.DirDownload, DownloadFiles: config.MaxTransferFiles}
	files := config.MaxTransferFiles + 3
	date := time.Date(2020, 4, 7, 12, 30, 5, 0, time.UTC)
	for i := range files {
		rel := fmt.Sprintf("dir%d/%d.txt", i%2, i)
		nas := filepath.Join(root, rel)
		e.write(nas, rel)
		if err := os.Chtimes(nas, date, date); err != nil {
			t.Fatal(err)
		}
	}
	var monitor transferMonitor
	type outcome struct {
		sum Summary
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		sum, err := syncPairWithMonitor(ctx, pair, "parallel-test", probe, e.db, manualSync, func(_, _ string) {}, &monitor)
		done <- outcome{sum, err}
	}()
	select {
	case <-probe.ready:
	case <-ctx.Done():
		<-done
		t.Fatal("the configured download workers never started")
	}
	active := monitor.snapshot()
	close(probe.release)
	result := <-done
	if len(active) != config.MaxTransferFiles {
		t.Fatalf("expected 12 live files, got %+v", active)
	}
	seen := map[string]bool{}
	for _, item := range active {
		if item.Upload || !item.Finished.IsZero() || item.File == "" || item.Size == 0 {
			t.Fatalf("incorrect active download: %+v", item)
		}
		if seen[item.File] {
			t.Fatalf("%s is being downloaded twice at once", item.File)
		}
		seen[item.File] = true
	}
	if result.err != nil || result.sum.Errors != 0 || result.sum.Downloaded != files || probe.peak.Load() != config.MaxTransferFiles {
		t.Fatalf("downloaded with peak %d: %+v, %v", probe.peak.Load(), result.sum, result.err)
	}
	for i := range files {
		rel := fmt.Sprintf("dir%d/%d.txt", i%2, i)
		stat, err := os.Stat(e.locPath(rel))
		if err != nil || !stat.ModTime().Equal(date) {
			t.Fatalf("%s did not preserve its date: %v, %v", rel, stat, err)
		}
		body, err := os.ReadFile(e.locPath(rel))
		if err != nil || string(body) != rel {
			t.Fatalf("%s copied incorrectly: %q, %v", rel, body, err)
		}
	}
}
