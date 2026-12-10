package core

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"foldersync/internal/config"
	"foldersync/internal/sshfs"
)

func startTestSFTP(t *testing.T) (address, fingerprint, rootPath string, attempts *atomic.Int64) {
	t.Helper()
	rootPath = t.TempDir()
	address, fingerprint, attempts = startTestSFTPAt(t, rootPath)
	return
}

func startTestSFTPAt(t *testing.T, rootPath string) (address, fingerprint string, attempts *atomic.Int64) {
	t.Helper()
	return startTestSFTPWithHandlers(t, rootPath, nil)
}

func startTestSFTPWithHandlers(t *testing.T, rootPath string, configure func(*sftp.Handlers, net.Conn)) (address, fingerprint string, attempts *atomic.Int64) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	files := testSFTPFiles{root}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		root.Close()
		t.Fatal(err)
	}
	attempts = &atomic.Int64{}
	sshConfig := &ssh.ServerConfig{PasswordCallback: func(conn ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
		attempts.Add(1)
		if conn.User() == "test" && string(password) == "pass" {
			return nil, nil
		}
		return nil, errors.New("invalid credentials")
	}}
	sshConfig.AddHostKey(signer)
	var group sync.WaitGroup
	group.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			group.Go(func() {
				defer conn.Close()
				sshConn, channels, requests, err := ssh.NewServerConn(conn, sshConfig)
				if err != nil {
					return
				}
				defer sshConn.Close()
				go ssh.DiscardRequests(requests)
				for incoming := range channels {
					if incoming.ChannelType() != "session" {
						incoming.Reject(ssh.UnknownChannelType, "SFTP test server")
						continue
					}
					channel, requests, err := incoming.Accept()
					if err != nil {
						return
					}
					for req := range requests {
						var subsystem struct{ Name string }
						ok := req.Type == "subsystem" && ssh.Unmarshal(req.Payload, &subsystem) == nil && subsystem.Name == "sftp"
						req.Reply(ok, nil)
						if ok {
							handlers := sftp.Handlers{FileGet: files, FilePut: files, FileCmd: files, FileList: files}
							if configure != nil {
								configure(&handlers, conn)
							}
							server := sftp.NewRequestServer(channel, handlers)
							server.Serve()
							server.Close()
							break
						}
					}
					channel.Close()
				}
			})
		}
	})
	t.Cleanup(func() {
		listener.Close()
		group.Wait()
		root.Close()
	})
	return listener.Addr().String(), ssh.FingerprintSHA256(signer.PublicKey()), attempts
}

type deniedSFTPWriter struct{}

func (deniedSFTPWriter) Filewrite(*sftp.Request) (io.WriterAt, error) {
	return nil, sftp.ErrSSHFxPermissionDenied
}

func TestSFTPUploadPermissionErrorIdentifiesCreateOrReopen(t *testing.T) {
	root := t.TempDir()
	const existing = ".fsync-resume-existing"
	if err := os.WriteFile(filepath.Join(root, existing), []byte("par"), 0o600); err != nil {
		t.Fatal(err)
	}
	addr, pin, _ := startTestSFTPWithHandlers(t, root, func(h *sftp.Handlers, _ net.Conn) {
		h.FilePut = deniedSFTPWriter{}
	})
	ctx := context.Background()
	client, err := sshfs.New(ctx, addr, "test", "pass", pin)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	for _, tc := range []struct {
		name, want string
		offset     int64
	}{
		{".fsync-resume-new", "could not create a temporary upload file", 0},
		// A partial is replayed from up to one window before its end.
		{existing, "could not reopen temporary upload file", 0},
	} {
		offset, err := client.PutPartial(ctx, "/"+tc.name, strings.NewReader("partial"), 7, time.Now(), nil)
		if offset != tc.offset || !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s returned offset %d and %v, want offset %d and %q", tc.name, offset, err, tc.offset, tc.want)
		}
	}
}

type testSFTPFiles struct{ root *os.Root }

func testSFTPPath(name string) string {
	if name == "/" {
		return "."
	}
	return filepath.FromSlash(strings.TrimPrefix(name, "/"))
}

func (f testSFTPFiles) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	return f.root.Open(testSFTPPath(r.Filepath))
}

func (f testSFTPFiles) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	flags := os.O_WRONLY
	p := r.Pflags()
	if p.Creat {
		flags |= os.O_CREATE
	}
	if p.Excl {
		flags |= os.O_EXCL
	}
	if p.Trunc {
		flags |= os.O_TRUNC
	}
	return f.root.OpenFile(testSFTPPath(r.Filepath), flags, 0o600)
}

func (f testSFTPFiles) Filecmd(r *sftp.Request) error {
	name := testSFTPPath(r.Filepath)
	switch r.Method {
	case "Mkdir":
		return f.root.Mkdir(name, 0o700)
	case "Setstat":
		if r.AttrFlags().Acmodtime {
			attrs := r.Attributes()
			return f.root.Chtimes(name, time.Unix(int64(attrs.Atime), 0), attrs.ModTime())
		}
	case "Rename":
		target := testSFTPPath(r.Target)
		_, err := f.root.Lstat(target)
		if err == nil {
			return os.ErrExist
		}
		if !os.IsNotExist(err) {
			return err
		}
		return f.root.Rename(name, target)
	case "Remove", "Rmdir":
		return f.root.Remove(name)
	}
	return fmt.Errorf("unsupported test command %s", r.Method)
}

func (f testSFTPFiles) PosixRename(r *sftp.Request) error {
	return f.root.Rename(testSFTPPath(r.Filepath), testSFTPPath(r.Target))
}

func (f testSFTPFiles) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	name := testSFTPPath(r.Filepath)
	if r.Method == "List" {
		dir, err := f.root.Open(name)
		if err != nil {
			return nil, err
		}
		defer dir.Close()
		entries, err := dir.ReadDir(-1)
		if err != nil {
			return nil, err
		}
		infos := make(testSFTPListing, 0, len(entries))
		for _, entry := range entries {
			info, err := entry.Info()
			if err != nil {
				return nil, err
			}
			infos = append(infos, info)
		}
		return infos, nil
	}
	info, err := f.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	return testSFTPListing{info}, nil
}

type testSFTPListing []os.FileInfo

func (l testSFTPListing) ListAt(out []os.FileInfo, offset int64) (int, error) {
	if offset >= int64(len(l)) {
		return 0, io.EOF
	}
	n := copy(out, l[offset:])
	if n < len(out) {
		return n, io.EOF
	}
	return n, nil
}

func TestMixedTransportPairsAndSFTPModifiedDates(t *testing.T) {
	address, fingerprint, sftpRoot, attempts := startTestSFTP(t)
	e := newEnv(t)
	a, webdavPair := newApp(t, e, nil)
	password := "pass"
	in := SFTPInput{SFTPServer: config.SFTPServer{Address: address, Username: "test"}, Password: &password}
	if d := a.TestSFTP(context.Background(), in); d.OK || d.Fingerprint != fingerprint || attempts.Load() != 0 {
		t.Fatalf("unverified host received authentication or did not report its fingerprint: %+v, auth attempts %d", d, attempts.Load())
	}
	in.Fingerprint = "ssh-ed25519 255 " + strings.Repeat("A", 43) + "="
	if d := a.TestSFTP(context.Background(), in); d.OK || d.Fingerprint != fingerprint || attempts.Load() != 0 {
		t.Fatalf("wrong WinSCP pin must reject the connection before authentication: %+v", d)
	}
	in.Fingerprint = `SshHostKeyFingerprint = "ssh-ed25519 255 ` + strings.TrimPrefix(fingerprint, "SHA256:") + `=";`
	if err := a.SetSFTP(context.Background(), in); err != nil {
		t.Fatal(err)
	}

	local := t.TempDir()
	pair, err := a.SavePair(config.Pair{Local: local, Remote: "/share", Transport: config.ProtocolSFTP})
	if err != nil {
		t.Fatal(err)
	}
	localFile := filepath.Join(local, "sample.txt")
	e.write(localFile, "sent by SFTP")
	modified := time.Date(2019, 5, 6, 7, 8, 9, 123400, time.UTC)
	if err := os.Chtimes(localFile, time.Time{}, modified); err != nil {
		t.Fatal(err)
	}
	if s := runOnce(t, a, pair.ID); s.LastError != "" || s.Summary.Uploaded != 1 || s.Summary.Warnings != 0 {
		t.Fatalf("SFTP upload: %+v", s)
	}
	serverFile := filepath.Join(sftpRoot, "share", "sample.txt")
	e.want(serverFile, "sent by SFTP")
	if f, err := os.Stat(serverFile); err != nil || !f.ModTime().Equal(modified.Truncate(time.Second)) {
		t.Fatalf("NAS file did not keep the modified date: %+v %v", f, err)
	}
	listing, err := a.BrowseRemoteUsing(context.Background(), "/", config.ProtocolSFTP)
	if err != nil || len(listing.Dirs) != 1 || listing.Dirs[0] != path.Dir("/share/sample.txt") {
		t.Fatalf("SFTP folder browser: %+v %v", listing, err)
	}

	e.write(localFile, "updated by SFTP")
	if s := runOnce(t, a, pair.ID); s.LastError != "" || s.Summary.Uploaded != 1 {
		t.Fatalf("SFTP replacement: %+v", s)
	}
	e.want(serverFile, "updated by SFTP")
	e.write(serverFile, "edited on the SFTP server")
	if s := runOnce(t, a, pair.ID); s.LastError != "" || s.Summary.Downloaded != 1 {
		t.Fatalf("SFTP download: %+v", s)
	}
	e.want(localFile, "edited on the SFTP server")

	e.write(e.locPath("webdav.txt"), "sent by WebDAV")
	if s := runOnce(t, a, webdavPair.ID); s.LastError != "" || s.Summary.Uploaded != 1 {
		t.Fatalf("existing WebDAV pair: %+v", s)
	}
	e.want(e.nasPath("webdav.txt"), "sent by WebDAV")

	webdavPair.Transport = config.ProtocolSFTP
	if _, err := a.SavePair(webdavPair); !errors.Is(err, ErrPathChanged) {
		t.Fatalf("switching the protocol must require a re-scan: %v", err)
	}
	preview, err := a.PreviewChange(context.Background(), webdavPair)
	if err != nil || !preview.ProtocolChanged || preview.CanMove {
		t.Fatalf("unexpected change preview: %+v %v", preview, err)
	}
	if _, err := a.SavePairWith(context.Background(), webdavPair, ChangeRescan); err != nil {
		t.Fatal(err)
	}
	if state, err := a.db.Load(webdavPair.ID); err != nil || len(state) != 0 {
		t.Fatalf("old protocol history was carried over: %+v %v", state, err)
	}
	e.want(e.nasPath("webdav.txt"), "sent by WebDAV")
}
