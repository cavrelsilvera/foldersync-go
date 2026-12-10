package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"

	"foldersync/internal/config"
	"foldersync/internal/remote"
	"foldersync/internal/sshfs"
)

const missingPacket = 17 << 20
const disconnectFileSize = missingPacket + (128 << 10) + 137

// Hold an earlier packet until the last packet of the same file reaches disk
// (or is read), then cut the TCP connection before either reply reaches the client.
type disconnectFiles struct {
	testSFTPFiles
	conn net.Conn
	cut  chan struct{}
}

type disconnectFile struct {
	*os.File
	server *disconnectFiles
}

func (s *disconnectFiles) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	f, err := s.testSFTPFiles.Fileread(r)
	if err != nil {
		return nil, err
	}
	return disconnectFile{f.(*os.File), s}, nil
}

func (s *disconnectFiles) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	f, err := s.testSFTPFiles.Filewrite(r)
	if err != nil {
		return nil, err
	}
	return disconnectFile{f.(*os.File), s}, nil
}

func (f disconnectFile) packet(b []byte, off int64, transfer func([]byte, int64) (int, error)) (int, error) {
	if off == missingPacket {
		select {
		case <-f.server.cut:
			return 0, io.ErrClosedPipe
		case <-time.After(5 * time.Second):
			return 0, errors.New("no later packet arrived while this packet was outstanding")
		}
	}
	n, err := transfer(b, off)
	if off+int64(n) == disconnectFileSize {
		f.server.conn.Close()
		close(f.server.cut)
	}
	return n, err
}

func (f disconnectFile) ReadAt(b []byte, off int64) (int, error) {
	return f.packet(b, off, f.File.ReadAt)
}

func (f disconnectFile) WriteAt(b []byte, off int64) (int, error) {
	return f.packet(b, off, f.File.WriteAt)
}

// withoutReconnect keeps a lost session lost, so the next run resumes.
type withoutReconnect struct {
	remote.Client
	remote.Resumable
}

func TestPipelinedSFTPResumesAfterTCPDisconnect(t *testing.T) {
	for _, direction := range []string{config.DirUpload, config.DirDownload} {
		t.Run(direction, func(t *testing.T) {
			e := newEnv(t)
			nas := t.TempDir()
			cut := make(chan struct{})
			var hooked atomic.Bool
			address, pin, _ := startTestSFTPWithHandlers(t, nas, func(h *sftp.Handlers, conn net.Conn) {
				if hooked.CompareAndSwap(false, true) {
					files := &disconnectFiles{h.FileGet.(testSFTPFiles), conn, cut}
					h.FileGet, h.FilePut = files, files
				}
			})
			pair := config.Pair{ID: "pipeline", Direction: direction, Transport: config.ProtocolSFTP, Local: e.local, Remote: "/"}
			source, destination := e.local, nas
			if direction == config.DirDownload {
				source, destination = nas, e.local
			}
			path := filepath.Join(source, "archive.bin")
			payload := make([]byte, disconnectFileSize)
			for i := range payload {
				payload[i] = byte(1 + (i^(i>>13))%251)
			}
			if err := os.WriteFile(path, payload, 0600); err != nil {
				t.Fatal(err)
			}
			date := time.Date(2017, 10, 2, 14, 11, 35, 456000000, time.UTC)
			if err := os.Chtimes(path, date, date); err != nil {
				t.Fatal(err)
			}
			var monitor transferMonitor
			run := func() (Summary, error) {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				client, err := sshfs.New(ctx, address, "test", "pass", pin)
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()
				return syncPairWithMonitor(ctx, pair, "test", withoutReconnect{client, client}, e.db, automaticSync, func(_, _ string) {}, &monitor)
			}
			first, err := run()
			select {
			case <-cut:
			default:
				t.Fatalf("the pipelined requests never reached the disconnect point: %+v, %v", first, err)
			}
			final := filepath.Join(destination, "archive.bin")
			if (first.Errors == 0 && err == nil) || first.Uploaded+first.Downloaded != 0 || exists(final) {
				t.Fatalf("an interrupted file was published or succeeded: %+v, %v", first, err)
			}
			partials, err := filepath.Glob(filepath.Join(destination, resumePrefix+"*"))
			if err != nil || len(partials) != 1 {
				t.Fatalf("missing interrupted file: %v, %v", partials, err)
			}
			part, err := os.ReadFile(partials[0])
			if err != nil {
				t.Fatal(err)
			}
			if direction == config.DirUpload {
				if len(part) != len(payload) || part[missingPacket] != 0 {
					t.Fatal("test server did not leave a full-length upload with a missing block")
				}
			} else if len(part) == 0 || len(part) > missingPacket || !bytes.Equal(part, payload[:len(part)]) {
				t.Fatalf("local partial was not the confirmed prefix (%d bytes)", len(part))
			}
			second, err := run()
			if err != nil || second.Errors != 0 || second.Uploaded+second.Downloaded != 1 {
				t.Fatalf("reconnection failed: %+v, %v", second, err)
			}
			v := monitor.snapshot()[0]
			if v.ResumeBytes <= 0 || v.ResumeBytes > missingPacket || v.Bytes != int64(len(payload)) || v.Error != "" {
				t.Fatalf("incorrect resume progress: %+v", v)
			}
			if direction == config.DirDownload && v.ResumeBytes != int64(len(part)) {
				t.Fatalf("download resumed at %d, expected %d", v.ResumeBytes, len(part))
			}
			got, err := os.ReadFile(final)
			if err != nil || !bytes.Equal(got, payload) || exists(partials[0]) {
				t.Fatalf("published content or partial cleanup was incorrect: %v", err)
			}
			for file, want := range map[string]time.Time{path: date, final: date.Truncate(time.Second)} {
				st, err := os.Stat(file)
				if err != nil || !st.ModTime().Equal(want) {
					t.Fatalf("modified date of %s: %v, %v, want %s", file, st, err, want)
				}
			}
		})
	}
}

func TestPipelinedUploadAdoptsLegacyPartial(t *testing.T) {
	e := newEnv(t)
	address, pin, nas, _ := startTestSFTP(t)
	ctx := context.Background()
	client, err := sshfs.New(ctx, address, "test", "pass", pin)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	pair := config.Pair{ID: "upgrade", Direction: config.DirUpload, Transport: config.ProtocolSFTP, Local: e.local, Remote: "/"}
	rel := "previous.bin"
	payload := bytes.Repeat([]byte("already in progress"), 300_000)
	if err := os.WriteFile(e.locPath(rel), payload, 0600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(e.locPath(rel))
	if err != nil {
		t.Fatal(err)
	}
	r := run{machine: "test", pair: pair, resume: client}
	r.resumeOwner = r.partialOwner()
	legacy := filepath.Join(nas, r.resumeName("upload", rel, fmt.Sprintf("%d:%d", fi.Size(), fi.ModTime().UnixNano())))
	const saved = (3 << 20) + 71
	if err := os.WriteFile(legacy, payload[:saved], 0600); err != nil {
		t.Fatal(err)
	}
	var monitor transferMonitor
	sum, err := syncPairWithMonitor(ctx, pair, "test", client, e.db, automaticSync, func(_, _ string) {}, &monitor)
	if err != nil || sum.Errors != 0 || sum.Uploaded != 1 || exists(legacy) {
		t.Fatalf("upgrade did not adopt the previous partial: %+v, %v", sum, err)
	}
	if got := monitor.snapshot()[0].ResumeBytes; got < saved-uploadReplay || got > saved {
		t.Fatalf("unexpected resume offset %d from a %d-byte legacy upload", got, saved)
	}
	got, err := os.ReadFile(filepath.Join(nas, rel))
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("file differs after upgrade: %v", err)
	}
}

type shortReplyFiles struct{ testSFTPFiles }
type shortReplyFile struct{ *os.File }

func (s shortReplyFiles) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	f, err := s.root.Open(testSFTPPath(r.Filepath))
	if err != nil {
		return nil, err
	}
	return shortReplyFile{f}, nil
}

func (f shortReplyFile) ReadAt(b []byte, off int64) (int, error) {
	return f.File.ReadAt(b[:min(8192, len(b))], off)
}

func TestPipelinedDownloadAcceptsShortDataReplies(t *testing.T) {
	root := t.TempDir()
	addr, pin, _ := startTestSFTPWithHandlers(t, root, func(h *sftp.Handlers, _ net.Conn) {
		h.FileGet = shortReplyFiles{h.FileGet.(testSFTPFiles)}
	})
	payload := bytes.Repeat([]byte("short server replies"), 81_000)
	if err := os.WriteFile(filepath.Join(root, "sample"), payload, 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	client, err := sshfs.New(ctx, addr, "test", "pass", pin)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	const start = 7_135
	body, _, err := client.GetFrom(ctx, "/sample", start)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	got, err := io.ReadAll(body)
	if err != nil || !bytes.Equal(got, payload[start:]) {
		t.Fatalf("short SFTP replies yielded %d bytes, want %d: %v", len(got), len(payload)-start, err)
	}
}
