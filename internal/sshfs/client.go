// Package sshfs implements the SFTP transport using a verified SSH host key.
package sshfs

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"foldersync/internal/remote"
)

const (
	// PipelineThreshold is the minimum file size for pipelined SFTP transfers.
	PipelineThreshold = 1 << 20
	packetSize        = 32 << 10
	pipelineRequests  = 16
	// This bound is part of the large-upload partial file format. A later
	// window can start only after every reply for the previous window arrived.
	pipelineWindow = pipelineRequests * packetSize
	statVFSWait    = 10 * time.Second
)

type HostKeyError struct{ Offered, Expected string }

func (e *HostKeyError) Error() string {
	if e.Expected == "" {
		return "verify this SFTP host fingerprint before connecting: " + e.Offered
	}
	return "the SFTP host key differs from the saved fingerprint. The server offered " + e.Offered
}

func Address(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if net.ParseIP(raw) != nil {
		return net.JoinHostPort(raw, "22"), nil
	}
	if !strings.Contains(raw, "://") {
		raw = "sftp://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "sftp" || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("enter an SFTP host or host:port; set the folder path on the pair")
	}
	port := u.Port()
	if port == "" {
		port = "22"
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > 65535 {
		return "", errors.New("the SFTP port must be between 1 and 65535")
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), strconv.Itoa(number)), nil
}

type hostFingerprint struct {
	digest     string
	algorithms []string
}

func ValidFingerprint(fingerprint string) bool {
	_, err := parseFingerprint(fingerprint)
	return err == nil
}

func parseFingerprint(raw string) (hostFingerprint, error) {
	const guidance = "enter a verified SHA-256 SSH fingerprint (SHA256:… or WinSCP format)"
	raw = strings.TrimSpace(raw)
	if field, value, ok := strings.Cut(raw, "="); ok && strings.EqualFold(strings.TrimSpace(field), "SshHostKeyFingerprint") {
		raw = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(value), ";,"))
	}
	if len(raw) >= 2 && (raw[0] == '"' || raw[0] == '\'') && raw[len(raw)-1] == raw[0] {
		raw = raw[1 : len(raw)-1]
	}

	var out hostFingerprint
	var checksum string
	fields := strings.Fields(raw)
	switch len(fields) {
	case 1:
		var ok bool
		checksum, ok = strings.CutPrefix(fields[0], "SHA256:")
		if !ok {
			return out, errors.New(guidance)
		}
	case 3:
		bits, err := strconv.Atoi(fields[1])
		if err != nil || bits <= 0 {
			return out, errors.New(guidance)
		}
		switch fields[0] {
		case ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521:
			out.algorithms = []string{fields[0]}
		case ssh.KeyAlgoRSA:
			out.algorithms = []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
		default:
			return out, errors.New("the WinSCP fingerprint names an unsupported SSH host-key algorithm")
		}
		checksum = strings.TrimPrefix(fields[2], "SHA256:")
	default:
		return out, errors.New(guidance)
	}

	encoding := base64.RawStdEncoding.Strict()
	if strings.HasSuffix(checksum, "=") {
		encoding = base64.StdEncoding.Strict()
	}
	digest, err := encoding.DecodeString(checksum)
	if err != nil || len(digest) != 32 {
		return out, errors.New(guidance)
	}
	out.digest = "SHA256:" + base64.RawStdEncoding.EncodeToString(digest)
	return out, nil
}

// idleConn bounds stalled network I/O after the handshake.
type idleConn struct {
	net.Conn
	ready atomic.Bool
}

func (c *idleConn) Read(p []byte) (int, error) {
	if c.ready.Load() {
		if err := c.SetReadDeadline(time.Now().Add(2 * time.Minute)); err != nil {
			return 0, err
		}
	}
	return c.Conn.Read(p)
}

func (c *idleConn) Write(p []byte) (int, error) {
	if c.ready.Load() {
		if err := c.SetWriteDeadline(time.Now().Add(2 * time.Minute)); err != nil {
			return 0, err
		}
	}
	return c.Conn.Write(p)
}

type session struct {
	conn  *ssh.Client
	files *sftp.Client
	stop  func() bool
}

func (s *session) close() {
	s.stop()
	s.conn.Close()
	s.files.Close()
}

type Client struct {
	mu        sync.RWMutex
	cur       *session
	gen       uint64
	dial      func(context.Context) (*session, error)
	scope     string
	noStatVFS atomic.Bool
}

var _ remote.Client = (*Client)(nil)

func New(ctx context.Context, address, user, password, fingerprint string) (*Client, error) {
	address, err := Address(address)
	if err != nil {
		return nil, err
	}
	var pin hostFingerprint
	if fingerprint != "" {
		pin, err = parseFingerprint(fingerprint)
		if err != nil {
			return nil, err
		}
	}
	dial := func(ctx context.Context) (*session, error) {
		return connect(ctx, address, user, password, fingerprint, pin)
	}
	s, err := dial(ctx)
	if err != nil {
		return nil, err
	}
	return &Client{cur: s, dial: dial, scope: address + "\x00" + user + "\x00" + pin.digest}, nil
}

func connect(ctx context.Context, address, user, password, fingerprint string, pin hostFingerprint) (*session, error) {
	conn, err := (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("cannot connect to the SFTP host: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	success := false
	defer func() {
		if !success {
			stop()
			conn.Close()
		}
	}()
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return nil, err
	}
	bounded := &idleConn{Conn: conn}
	cc, channels, requests, err := ssh.NewClientConn(bounded, address, &ssh.ClientConfig{
		User:              user,
		HostKeyAlgorithms: pin.algorithms,
		Auth:              []ssh.AuthMethod{ssh.Password(password)},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			offered := ssh.FingerprintSHA256(key)
			if offered != pin.digest {
				return &HostKeyError{Offered: offered, Expected: fingerprint}
			}
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("SFTP sign-in failed: %w", err)
	}
	client := ssh.NewClient(cc, channels, requests)
	files, err := sftp.NewClient(client, sftp.UseConcurrentWrites(true), sftp.MaxConcurrentRequestsPerFile(pipelineRequests))
	if err != nil {
		client.Close()
		return nil, fmt.Errorf("cannot open the SFTP file transfer service: %w", err)
	}
	if err := conn.SetDeadline(time.Now().Add(2 * time.Minute)); err != nil {
		client.Close()
		return nil, err
	}
	bounded.ready.Store(true)
	success = true
	return &session{conn: client, files: files, stop: stop}, nil
}

func (c *Client) ResumeScope() string { return c.scope }

func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cur.close()
}

func (c *Client) fs() *sftp.Client {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cur.files
}

// Generation identifies the current SSH session for Reconnect.
func (c *Client) Generation() uint64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.gen
}

// Reconnect replaces the session that served generation seen. A caller that
// saw an older generation finds the session already replaced.
func (c *Client) Reconnect(ctx context.Context, seen uint64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen != seen {
		return nil
	}
	s, err := c.dial(ctx)
	if err != nil {
		return err
	}
	c.cur.close()
	c.cur = s
	c.gen++
	return nil
}

// FreeSpace reports the space available to this user in dir. ok is false
// when the server does not answer statvfs@openssh.com.
func (c *Client) FreeSpace(dir string) (free int64, ok bool, err error) {
	files := c.fs()
	if c.noStatVFS.Load() {
		return 0, false, nil
	}
	if _, ok := files.HasExtension("statvfs@openssh.com"); !ok {
		c.noStatVFS.Store(true)
		return 0, false, nil
	}
	type reply struct {
		vfs *sftp.StatVFS
		err error
	}
	done := make(chan reply, 1)
	go func() {
		vfs, err := files.StatVFS(dir)
		done <- reply{vfs, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			return 0, false, translate(r.err)
		}
		unit := r.vfs.Frsize
		if unit == 0 {
			unit = r.vfs.Bsize
		}
		return int64(min(r.vfs.Bavail*unit, 1<<62)), true, nil
	case <-time.After(statVFSWait):
		// Some servers never answer it.
		c.noStatVFS.Store(true)
		return 0, false, nil
	}
}

func translate(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return remote.ErrNotFound
	}
	return err
}

func entry(p string, fi os.FileInfo) remote.Entry {
	return remote.Entry{
		Path: p, Name: path.Base(p), IsDir: fi.IsDir(), Size: fi.Size(), ModTime: fi.ModTime(),
		Unsupported: !fi.IsDir() && !fi.Mode().IsRegular(),
	}
}

func (c *Client) List(ctx context.Context, p string) ([]remote.Entry, error) {
	entries, err := c.fs().ReadDirContext(ctx, p)
	if err != nil {
		return nil, translate(err)
	}
	out := make([]remote.Entry, 0, len(entries))
	for _, fi := range entries {
		name := fi.Name()
		if name == "." || name == ".." {
			continue
		}
		if strings.ContainsAny(name, "/\\") || !filepath.IsLocal(name) {
			return nil, fmt.Errorf("the SFTP folder %s contains an unsupported filename %q", p, name)
		}
		out = append(out, entry(path.Join(p, name), fi))
	}
	return out, nil
}

func (c *Client) Stat(_ context.Context, p string) (remote.Entry, error) {
	fi, err := c.fs().Lstat(p)
	if err != nil {
		return remote.Entry{}, translate(err)
	}
	return entry(p, fi), nil
}

// SetExistingModifiedDate updates the attributes of an existing regular file.
// A size or date change since discovery means the caller must compare it again.
func (c *Client) SetExistingModifiedDate(ctx context.Context, p string, size int64, prior, date time.Time) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if date.Unix() < 0 || date.Unix() > 1<<32-1 {
		return false, errors.New("the modified date is outside the SFTP server’s supported range")
	}
	fi, err := c.fs().Lstat(p)
	if err != nil {
		return false, translate(err)
	}
	if !fi.Mode().IsRegular() || fi.Size() != size || !fi.ModTime().Equal(prior) {
		return false, nil
	}
	attrs := fi.Sys().(*sftp.FileStat)
	date = date.Truncate(time.Second)
	if err := c.fs().Chtimes(p, time.Unix(int64(attrs.Atime), 0), date); err != nil {
		return false, fmt.Errorf("the SFTP server could not set the modified date: %w", err)
	}
	fi, err = c.fs().Lstat(p)
	if err != nil {
		return false, translate(err)
	}
	if !fi.Mode().IsRegular() || fi.Size() != size || !fi.ModTime().Equal(date) {
		return false, errors.New("could not verify the saved modified date over SFTP")
	}
	return true, nil
}

func (c *Client) Put(_ context.Context, p string, source io.Reader, size int64, date time.Time) error {
	return c.writeUpload(p, source, size, 0, 0, date, os.O_CREATE|os.O_EXCL, nil)
}

func (c *Client) PutPartial(ctx context.Context, p string, source io.ReadSeeker, size int64, date time.Time, report func(int64)) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var partialSize int64
	flags := os.O_CREATE | os.O_EXCL
	fi, err := c.fs().Lstat(p)
	switch {
	case err == nil:
		if !fi.Mode().IsRegular() || fi.Size() > size {
			return 0, errors.New("the SFTP partial file has an unexpected type or size")
		}
		partialSize, flags = fi.Size(), 0
	case !os.IsNotExist(err):
		return 0, fmt.Errorf("SFTP could not inspect temporary upload file %q: %w", p, translate(err))
	}
	offset := partialSize
	if size >= PipelineThreshold {
		// Writes can land out of order, even if the last packet extended the
		// partial to its final size. Only the last window can contain holes.
		offset = max(0, partialSize-pipelineWindow)
	}
	if _, err := source.Seek(offset, io.SeekStart); err != nil {
		return offset, fmt.Errorf("could not seek in the local source file: %w", err)
	}
	return offset, c.writeUpload(p, source, size, offset, partialSize, date, flags, report)
}

type uploadProgressWriter struct {
	io.Writer
	path   string
	sent   int64
	report func(int64)
}

func (w *uploadProgressWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	w.sent += int64(n)
	if w.report != nil {
		w.report(w.sent)
	}
	if err != nil {
		err = fmt.Errorf("SFTP could not write to temporary upload file %q at byte %d: %w", w.path, w.sent, translate(err))
	}
	return n, err
}

func (c *Client) writeUpload(p string, source io.Reader, size, offset, partialSize int64, date time.Time, flags int, report func(int64)) error {
	if date.Unix() < 0 || date.Unix() > 1<<32-1 {
		return errors.New("the modified date is outside the SFTP server’s supported range")
	}
	f, err := c.fs().OpenFile(p, os.O_WRONLY|flags)
	if err != nil {
		if flags == 0 {
			return &ReopenError{Path: p, Err: translate(err)}
		}
		return fmt.Errorf("SFTP could not create a temporary upload file in %q: %w", path.Dir(p), statusError{translate(err)})
	}
	if flags == 0 {
		fi, err := f.Stat()
		if err != nil {
			f.Close()
			return fmt.Errorf("SFTP could not check the open temporary upload file %q: %w", p, translate(err))
		}
		if !fi.Mode().IsRegular() || fi.Size() != partialSize {
			f.Close()
			return errors.New("the SFTP partial file changed before resuming")
		}
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			f.Close()
			return fmt.Errorf("could not seek in the SFTP temporary upload file %q: %w", p, err)
		}
	}
	var n int64
	var copyErr error
	if report != nil {
		report(offset)
	}
	writer := &uploadProgressWriter{Writer: f, path: p, sent: offset, report: report}
	if offset < size {
		bufSize := packetSize
		if size >= PipelineThreshold {
			bufSize = pipelineWindow
		}
		n, copyErr = io.CopyBuffer(writer, io.LimitReader(source, size-offset), make([]byte, bufSize))
	}
	closeErr := f.Close()
	if closeErr != nil {
		closeErr = fmt.Errorf("SFTP could not close temporary upload file %q: %w", p, translate(closeErr))
	}
	if err := errors.Join(copyErr, closeErr); err != nil {
		return err
	}
	if offset+n != size {
		return fmt.Errorf("upload incomplete: sent %d of %d bytes", offset+n, size)
	}
	date = date.Truncate(time.Second)
	if err := c.fs().Chtimes(p, date, date); err != nil {
		return fmt.Errorf("SFTP could not set the modified date on temporary upload file %q: %w", p, translate(err))
	}
	stat, err := c.fs().Stat(p)
	if err != nil {
		return fmt.Errorf("SFTP could not verify the finished temporary upload file %q: %w", p, translate(err))
	}
	if stat.Size() != size || !stat.ModTime().Equal(date) {
		return errors.New("the SFTP server did not retain the source modified date")
	}
	return nil
}

func (c *Client) Get(ctx context.Context, p string) (io.ReadCloser, int64, error) {
	return c.GetFrom(ctx, p, 0)
}

type downloadRequests struct {
	file      *sftp.File
	remaining int64
	window    int
}

func (r *downloadRequests) Read(b []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	limit := min(int64(len(b)), int64(r.window), r.remaining)
	n, err := r.file.Read(b[:limit])
	r.remaining -= int64(n)
	// The SFTP library treats a short pipelined DATA reply as EOF. Some
	// servers cap their replies below 32 KiB even before the end of a file.
	// Its single-packet reader handles those short replies incrementally.
	if err == io.EOF && n > 0 && r.remaining > 0 && r.window > packetSize {
		r.window = packetSize
		err = nil
	}
	return n, err
}

func (c *Client) GetFrom(ctx context.Context, p string, offset int64) (io.ReadCloser, int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	f, err := c.fs().Open(p)
	if err != nil {
		return nil, 0, translate(err)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, translate(err)
	}
	if offset > fi.Size() {
		f.Close()
		return nil, 0, errors.New("the server file is shorter than the saved download")
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			f.Close()
			return nil, 0, err
		}
	}
	if fi.Size() >= PipelineThreshold && offset < fi.Size() {
		// A window-sized Read pipelines the SFTP requests. The reader exposes
		// their data in order, so a local partial is always a contiguous prefix.
		reader := bufio.NewReaderSize(&downloadRequests{f, fi.Size() - offset, pipelineWindow}, pipelineWindow)
		return struct {
			io.Reader
			io.Closer
		}{reader, f}, fi.Size(), nil
	}
	return f, fi.Size(), nil
}

func (c *Client) Mkcol(ctx context.Context, p string) error {
	err := c.fs().Mkdir(p)
	if err != nil {
		if fi, statErr := c.Stat(ctx, p); statErr == nil && fi.IsDir {
			return nil
		}
	}
	return translate(err)
}

func (c *Client) MkcolAll(ctx context.Context, p string) error {
	p = path.Clean("/" + p)
	if p == "/" {
		return nil
	}
	fi, err := c.Stat(ctx, p)
	if err == nil {
		if !fi.IsDir {
			return fmt.Errorf("%s is not a directory on the SFTP server", p)
		}
		return nil
	}
	if !errors.Is(err, remote.ErrNotFound) {
		return err
	}
	if err := c.MkcolAll(ctx, path.Dir(p)); err != nil {
		return err
	}
	return c.Mkcol(ctx, p)
}

func (c *Client) Move(ctx context.Context, src, dst string) error {
	if _, ok := c.fs().HasExtension("posix-rename@openssh.com"); ok {
		return translate(c.fs().PosixRename(src, dst))
	}
	if _, err := c.Stat(ctx, dst); err == nil {
		return errors.New("the SFTP server does not support safely replacing an existing file")
	} else if !errors.Is(err, remote.ErrNotFound) {
		return err
	}
	return c.MoveNew(ctx, src, dst)
}

func (c *Client) MoveNew(_ context.Context, src, dst string) error {
	return translate(c.fs().Rename(src, dst))
}

func (c *Client) Delete(ctx context.Context, p string) error {
	fi, err := c.Stat(ctx, p)
	if err == nil {
		if fi.IsDir {
			err = translate(c.fs().RemoveDirectory(p))
		} else {
			err = translate(c.fs().Remove(p))
		}
	}
	if errors.Is(err, remote.ErrNotFound) {
		return nil
	}
	return err
}

// ReopenError means an existing partial could not be opened for writing again.
type ReopenError struct {
	Path string
	Err  error
}

func (e *ReopenError) Error() string {
	return fmt.Sprintf("SFTP could not reopen temporary upload file %q for writing: %v", e.Path, statusError{e.Err})
}

func (e *ReopenError) Unwrap() error { return e.Err }

// statusError names the SFTP status that the library turns into an os error.
type statusError struct{ err error }

func (e statusError) Error() string {
	switch {
	case errors.Is(e.err, os.ErrPermission):
		return "the server answered SSH_FX_PERMISSION_DENIED (3)"
	case errors.Is(e.err, os.ErrNotExist):
		return "the server answered SSH_FX_NO_SUCH_FILE (2)"
	}
	return e.err.Error()
}

func (e statusError) Unwrap() error { return e.err }

// Reason is the server's answer to the reopen.
func (e *ReopenError) Reason() string { return StatusText(e.Err) }

// Refused reports a server that answered with permission denied or the
// generic SSH_FX_FAILURE, rather than a lost connection.
func Refused(err error) bool {
	var status *sftp.StatusError
	return errors.Is(err, os.ErrPermission) || errors.As(err, &status) && status.FxCode() == sftp.ErrSSHFxFailure
}

// StatusText is the server's answer, with the SFTP status the library hides.
func StatusText(err error) string { return statusError{err}.Error() }

// ResumeProbe is what a test upload in the start folder showed about resuming.
type ResumeProbe struct {
	Checked  bool   // false: the probe file could not be written here
	Allowed  bool   // the server reopened an existing file for writing
	Reason   string // the server's answer when not checked or not allowed
	Leftover string // probe file the server would not delete
	Folder   string
}

// ProbeUploadResume writes a 1-byte file, reopens it for writing the way a
// resumed upload does, and removes it. SFTP has no capability flag for this.
func (c *Client) ProbeUploadResume() ResumeProbe {
	dir, err := c.fs().Getwd()
	if err != nil || dir == "" {
		dir = "."
	}
	return c.ProbeUploadResumeIn(dir)
}

// ProbeUploadResumeIn runs the same check in dir.
func (c *Client) ProbeUploadResumeIn(dir string) ResumeProbe {
	files := c.fs()
	b := make([]byte, 6)
	rand.Read(b)
	name := path.Join(dir, ".fsync-probe-"+hex.EncodeToString(b))
	probe := ResumeProbe{Folder: dir}
	write := func(flags int, offset int64) error {
		f, err := files.OpenFile(name, os.O_WRONLY|flags)
		if err != nil {
			return err
		}
		_, err = f.WriteAt([]byte{'1'}, offset)
		return errors.Join(err, f.Close())
	}
	if err := write(os.O_CREATE|os.O_EXCL, 0); err != nil {
		probe.Reason = StatusText(translate(err))
		files.Remove(name)
		return probe
	}
	probe.Checked = true
	if err := write(0, 1); err != nil {
		if !Refused(err) {
			probe.Checked = false
		}
		probe.Reason = StatusText(translate(err))
	} else {
		probe.Allowed = true
	}
	if err := files.Remove(name); err != nil {
		probe.Leftover = name
	}
	return probe
}
