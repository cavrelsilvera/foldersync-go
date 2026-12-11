// Package ftps implements the FTP transport with explicit TLS (AUTH TLS).
// Every control and data connection is encrypted; plain FTP is not offered.
package ftps

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jlaffaye/ftp"

	"foldersync/internal/dav"
	"foldersync/internal/remote"
)

const (
	DefaultPort = "21"
	// maxConnections bounds the sessions one client opens. The engine runs
	// up to 12 transfers per direction; FTP runs one command per session.
	maxConnections = 16
	dialTimeout    = 15 * time.Second
	// idleCheck is how long a pooled session may sit before it is probed.
	idleCheck = 30 * time.Second
	// stallTimeout bounds a data transfer that stops moving.
	stallTimeout = 2 * time.Minute
)

// Address normalizes host, host:port or ftp://host[:port] to host:port.
func Address(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if net.ParseIP(raw) != nil {
		return net.JoinHostPort(raw, DefaultPort), nil
	}
	if !strings.Contains(raw, "://") {
		raw = "ftp://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "ftp" && u.Scheme != "ftpes") || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("enter an FTP host or host:port; set the folder path on the pair")
	}
	port := u.Port()
	if port == "" {
		port = DefaultPort
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > 65535 {
		return "", errors.New("the FTP port must be between 1 and 65535")
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), strconv.Itoa(number)), nil
}

// ReplyError is an FTP reply that refused a command.
type ReplyError struct {
	Op, Path string
	Code     int
	Msg      string
}

func (e *ReplyError) Error() string {
	msg := strings.TrimSpace(strings.ReplaceAll(e.Msg, "\n", " "))
	if e.Path == "" {
		return fmt.Sprintf("the FTP server answered %d to %s: %s", e.Code, e.Op, msg)
	}
	return fmt.Sprintf("the FTP server answered %d to %s %s: %s", e.Code, e.Op, e.Path, msg)
}

// signInOp names the USER/PASS exchange in a ReplyError.
const signInOp = "sign-in as"

// Is makes reply 530 to the sign-in match remote.ErrAuthFailed.
func (e *ReplyError) Is(target error) bool {
	return target == remote.ErrAuthFailed && e.Code == 530 && e.Op == signInOp
}

// Code returns the FTP reply code in err, or 0.
func Code(err error) int {
	var reply *ReplyError
	if errors.As(err, &reply) {
		return reply.Code
	}
	var proto *textproto.Error
	if errors.As(err, &proto) {
		return proto.Code
	}
	return 0
}

func wrap(err error, op, p string) error {
	var proto *textproto.Error
	if errors.As(err, &proto) {
		return &ReplyError{Op: op, Path: p, Code: proto.Code, Msg: proto.Msg}
	}
	if err == nil {
		return nil
	}
	if p == "" {
		return fmt.Errorf("FTP %s failed: %w", op, err)
	}
	return fmt.Errorf("FTP %s %s failed: %w", op, p, err)
}

// broken reports an error after which a session should not be reused.
func broken(err error) bool {
	if err == nil {
		return false
	}
	switch Code(err) {
	case 0, ftp.StatusNotAvailable, ftp.StatusCanNotOpenDataConnection, ftp.StatusTransfertAborted:
		return true
	}
	return false
}

// Options describe one FTP account.
type Options struct {
	Address, User, Password string
	TLS                     dav.TLSOptions
	noMLSD                  bool // tests: behave as with a server without MLSD
}

type session struct {
	conn *ftp.ServerConn
	used time.Time
}

// Features the server announced at sign-in.
type Features struct {
	MLSD    bool // precise listings
	SetTime bool // MFMT: modified dates can be kept
	GetTime bool // MDTM
	Resume  bool // REST STREAM
}

type Client struct {
	opt      Options
	host     string
	tls      *tls.Config
	features Features

	// upload and download pace every session of the pool together.
	upload, download *remote.Limiter

	mu     sync.Mutex
	idle   []*session
	open   int
	limit  int
	wake   chan struct{}
	closed bool
}

var _ remote.Client = (*Client)(nil)
var _ remote.Resumable = (*Client)(nil)
var _ remote.Limited = (*Client)(nil)

// New signs in once to check the account, then keeps that session for reuse.
func New(ctx context.Context, opt Options) (*Client, error) {
	address, err := Address(opt.Address)
	if err != nil {
		return nil, err
	}
	opt.Address = address
	host, _, _ := net.SplitHostPort(address)
	cfg := dav.TLSConfig(opt.TLS, host)
	c := &Client{opt: opt, host: host, tls: cfg, limit: maxConnections, wake: make(chan struct{})}
	conn, err := c.dial(ctx, false)
	if err != nil {
		return nil, err
	}
	c.features = Features{
		MLSD:    conn.IsTimePreciseInList(),
		SetTime: conn.IsSetTimeSupported(),
		GetTime: conn.IsGetTimeSupported(),
	}
	// The library hides FEAT, so REST is tried and a refusal is remembered.
	c.features.Resume = true
	if !c.features.MLSD {
		// Without MLSD, listings need LIST -a so hidden .fsync- files show.
		conn.Quit()
		if conn, err = c.dial(ctx, true); err != nil {
			return nil, err
		}
	}
	c.open = 1
	c.idle = []*session{{conn: conn, used: time.Now()}}
	return c, nil
}

// SetLimiters paces the uploads and downloads of this client. Call it before
// the client transfers anything.
func (c *Client) SetLimiters(upload, download *remote.Limiter) {
	c.upload, c.download = upload, download
}

// Features returns what the server announced.
func (c *Client) Features() Features { return c.features }

// DateWarning explains why uploads cannot keep their modified dates.
func (c *Client) DateWarning() string {
	if c.features.SetTime {
		return ""
	}
	return "this FTP server cannot set modified dates (it does not support MFMT), so uploaded files show the upload time on the server"
}

func (c *Client) dial(ctx context.Context, listHidden bool) (*ftp.ServerConn, error) {
	// Many servers accept a data connection only when it resumes the TLS
	// session of its own control connection. Each session therefore gets
	// its own cache: the control connection starts it, data connections
	// resume it, and no session borrows another one's ticket.
	cfg := c.tls.Clone()
	cfg.ClientSessionCache = tls.NewLRUClientSessionCache(1)
	conn, err := ftp.Dial(c.opt.Address,
		ftp.DialWithContext(ctx),
		ftp.DialWithDialer(net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}),
		ftp.DialWithTimeout(dialTimeout),
		ftp.DialWithShutTimeout(stallTimeout),
		ftp.DialWithExplicitTLS(cfg),
		ftp.DialWithForceListHidden(listHidden),
		ftp.DialWithDisabledMLSD(c.opt.noMLSD),
	)
	if err != nil {
		var proto *textproto.Error
		if errors.As(err, &proto) && strings.Contains(strings.ToUpper(proto.Msg), "AUTH") {
			return nil, &ReplyError{Op: "AUTH TLS", Code: proto.Code, Msg: proto.Msg}
		}
		return nil, wrap(dav.Explain(err, c.host), "connection to", c.opt.Address)
	}
	if err := conn.Login(c.opt.User, c.opt.Password); err != nil {
		conn.Quit()
		return nil, wrap(err, signInOp, c.opt.User)
	}
	return conn, nil
}

func (c *Client) ResumeScope() string {
	return "ftp\x00" + c.opt.Address + "\x00" + c.opt.User
}

func (c *Client) Close() {
	c.mu.Lock()
	idle := c.idle
	c.idle, c.closed = nil, true
	c.open -= len(idle)
	c.mu.Unlock()
	for _, s := range idle {
		s.conn.Quit()
	}
}

func (c *Client) signal() {
	close(c.wake)
	c.wake = make(chan struct{})
}

// acquire returns a signed-in session for one operation.
func (c *Client) acquire(ctx context.Context) (*ftp.ServerConn, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			return nil, errors.New("the FTP connection is closed")
		}
		if n := len(c.idle); n > 0 {
			s := c.idle[n-1]
			c.idle = c.idle[:n-1]
			c.mu.Unlock()
			if time.Since(s.used) > idleCheck {
				if err := s.conn.NoOp(); err != nil {
					s.conn.Quit()
					c.drop()
					continue
				}
			}
			return s.conn, nil
		}
		if c.open < c.limit {
			c.open++
			c.mu.Unlock()
			conn, err := c.dial(ctx, !c.features.MLSD)
			if err == nil {
				return conn, nil
			}
			c.mu.Lock()
			c.open--
			busy := c.open > 0
			if busy && (Code(err) == ftp.StatusNotAvailable || Code(err) == ftp.StatusNotLoggedIn) {
				// The server allows fewer sessions per user; wait for one.
				c.limit = c.open
				c.mu.Unlock()
				continue
			}
			c.mu.Unlock()
			return nil, err
		}
		wake := c.wake
		c.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (c *Client) drop() {
	c.mu.Lock()
	c.open--
	c.signal()
	c.mu.Unlock()
}

// release returns a session to the pool, or closes it after a failure.
func (c *Client) release(conn *ftp.ServerConn, err error) {
	c.mu.Lock()
	if broken(err) || c.closed {
		c.open--
		c.signal()
		c.mu.Unlock()
		conn.Quit()
		return
	}
	c.idle = append(c.idle, &session{conn: conn, used: time.Now()})
	c.signal()
	c.mu.Unlock()
}

// do runs fn on a pooled session. A session that was lost is replaced and
// fn runs once more.
func (c *Client) do(ctx context.Context, fn func(*ftp.ServerConn) error) error {
	for try := 0; ; try++ {
		conn, err := c.acquire(ctx)
		if err != nil {
			return err
		}
		stop := context.AfterFunc(ctx, func() { conn.Quit() })
		err = fn(conn)
		if !stop() {
			err = errors.Join(ctx.Err(), err)
			c.release(conn, errors.New("canceled"))
			return err
		}
		c.release(conn, err)
		if err == nil || !broken(err) || try == 1 || ctx.Err() != nil {
			return err
		}
	}
}

func safeName(name string) bool {
	return name != "" && !strings.ContainsAny(name, "/\\") && filepath.IsLocal(name)
}

func (c *Client) entry(p string, e *ftp.Entry) remote.Entry {
	return remote.Entry{
		Path: p, Name: path.Base(p), IsDir: e.Type == ftp.EntryTypeFolder,
		Unsupported: e.Type == ftp.EntryTypeLink, Size: int64(e.Size), ModTime: e.Time.UTC(),
	}
}

func (c *Client) List(ctx context.Context, p string) ([]remote.Entry, error) {
	var out []remote.Entry
	err := c.do(ctx, func(conn *ftp.ServerConn) error {
		out = out[:0]
		entries, err := conn.List(p)
		if err != nil {
			return wrap(err, "listing of", p)
		}
		for _, e := range entries {
			name := e.Name
			if name == "." || name == ".." {
				continue
			}
			if e.Type == ftp.EntryTypeFolder && strings.Contains(name, "/") {
				continue // MLSD names the listed folder itself (type=cdir) by path
			}
			if !safeName(name) {
				return fmt.Errorf("the FTP folder %s contains an unsupported filename %q", p, name)
			}
			item := c.entry(path.Join(p, name), e)
			if !c.features.MLSD && !item.IsDir && !item.Unsupported && c.features.GetTime {
				// LIST shows minutes at best; MDTM gives the exact second, the
				// same value Stat reports.
				t, err := conn.GetTime(item.Path)
				if err != nil {
					return wrap(err, "MDTM", item.Path)
				}
				item.ModTime = t.UTC()
			}
			out = append(out, item)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) Stat(ctx context.Context, p string) (remote.Entry, error) {
	var out remote.Entry
	err := c.do(ctx, func(conn *ftp.ServerConn) error {
		var err error
		out, err = c.statOn(conn, p)
		return err
	})
	return out, err
}

func (c *Client) statOn(conn *ftp.ServerConn, p string) (remote.Entry, error) {
	p = path.Clean("/" + p)
	if c.features.MLSD {
		e, err := conn.GetEntry(p)
		if err != nil {
			if code := Code(err); code >= 500 {
				return remote.Entry{}, remote.ErrNotFound
			}
			return remote.Entry{}, wrap(err, "MLST", p)
		}
		if p == "/" {
			e.Type = ftp.EntryTypeFolder
		}
		return c.entry(p, e), nil
	}
	if p == "/" {
		return remote.Entry{Path: p, Name: "/", IsDir: true}, nil
	}
	if !c.features.GetTime {
		return c.statByListing(conn, p)
	}
	size, err := conn.FileSize(p)
	if err == nil {
		t, err := conn.GetTime(p)
		if err != nil {
			return remote.Entry{}, wrap(err, "MDTM", p)
		}
		return remote.Entry{Path: p, Name: path.Base(p), Size: size, ModTime: t.UTC()}, nil
	}
	if Code(err) < 500 {
		return remote.Entry{}, wrap(err, "SIZE", p)
	}
	if err := conn.ChangeDir(p); err == nil {
		return remote.Entry{Path: p, Name: path.Base(p), IsDir: true}, nil
	} else if Code(err) < 500 {
		return remote.Entry{}, wrap(err, "CWD", p)
	}
	return remote.Entry{}, remote.ErrNotFound
}

// statByListing finds p in its parent's listing, for servers without MDTM.
func (c *Client) statByListing(conn *ftp.ServerConn, p string) (remote.Entry, error) {
	entries, err := conn.List(path.Dir(p))
	if err != nil {
		if Code(err) >= 500 {
			return remote.Entry{}, remote.ErrNotFound
		}
		return remote.Entry{}, wrap(err, "listing of", path.Dir(p))
	}
	for _, e := range entries {
		if e.Name == path.Base(p) {
			return c.entry(p, e), nil
		}
	}
	return remote.Entry{}, remote.ErrNotFound
}

// progressReader stops an upload on cancel and reports bytes sent.
type progressReader struct {
	ctx    context.Context
	r      io.Reader
	sent   int64
	report func(int64)
}

func (r *progressReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.r.Read(p)
	r.sent += int64(n)
	if r.report != nil && n > 0 {
		r.report(r.sent)
	}
	return n, err
}

// paced reads at most size bytes of source at the upload limit.
func (c *Client) paced(ctx context.Context, source io.Reader, size int64) io.Reader {
	return remote.LimitReader(ctx, io.LimitReader(source, size), c.upload)
}

func (c *Client) Put(ctx context.Context, p string, source io.Reader, size int64, date time.Time) error {
	return c.do(ctx, func(conn *ftp.ServerConn) error {
		reader := &progressReader{ctx: ctx, r: c.paced(ctx, source, size)}
		if err := conn.Stor(p, reader); err != nil {
			return wrap(err, "upload to", p)
		}
		return c.finishUpload(conn, p, size, date)
	})
}

// PutPartial continues the server partial p from its current size. A server
// that refuses REST gets the whole file again.
func (c *Client) PutPartial(ctx context.Context, p string, source io.ReadSeeker, size int64, date time.Time, report func(int64)) (int64, error) {
	var start int64
	err := c.do(ctx, func(conn *ftp.ServerConn) error {
		offset := int64(0)
		cur, err := c.statOn(conn, p)
		switch {
		case err == nil:
			if cur.IsDir || cur.Unsupported || cur.Size > size {
				return errors.New("the FTP partial file has an unexpected type or size")
			}
			if c.features.Resume {
				offset = cur.Size
			}
		case !errors.Is(err, remote.ErrNotFound):
			return err
		}
		start = offset
		if report != nil {
			report(offset)
		}
		if _, err := source.Seek(offset, io.SeekStart); err != nil {
			return fmt.Errorf("could not seek in the local source file: %w", err)
		}
		if offset < size || offset == 0 {
			reader := &progressReader{ctx: ctx, r: c.paced(ctx, source, size-offset), sent: offset, report: report}
			err := conn.StorFrom(p, reader, uint64(offset))
			if err != nil && offset > 0 && !broken(err) {
				// The server refused to continue the file: send all of it.
				c.features.Resume = false
				start = 0
				if _, err := source.Seek(0, io.SeekStart); err != nil {
					return fmt.Errorf("could not seek in the local source file: %w", err)
				}
				reader = &progressReader{ctx: ctx, r: c.paced(ctx, source, size), report: report}
				if report != nil {
					report(0)
				}
				err = conn.Stor(p, reader)
			}
			if err != nil {
				return wrap(err, "upload to", p)
			}
		}
		return c.finishUpload(conn, p, size, date)
	})
	return start, err
}

// finishUpload sets the modified date and checks the stored size.
func (c *Client) finishUpload(conn *ftp.ServerConn, p string, size int64, date time.Time) error {
	date = date.Truncate(time.Second)
	if c.features.SetTime {
		if err := conn.SetTime(p, date); err != nil {
			return wrap(err, "MFMT", p)
		}
	}
	st, err := c.statOn(conn, p)
	if err != nil {
		return fmt.Errorf("could not verify the finished FTP upload %q: %w", p, err)
	}
	if st.Size != size {
		return fmt.Errorf("upload incomplete: the server holds %d of %d bytes", st.Size, size)
	}
	if c.features.SetTime && !st.ModTime.Equal(date.UTC()) {
		return errors.New("the FTP server did not retain the source modified date")
	}
	return nil
}

func (c *Client) Get(ctx context.Context, p string) (io.ReadCloser, int64, error) {
	return c.GetFrom(ctx, p, 0)
}

// download holds its session until Close.
type download struct {
	c        *Client
	conn     *ftp.ServerConn
	resp     *ftp.Response
	body     io.Reader // resp at the download limit
	stop     func() bool
	readErr  error
	once     sync.Once
	finished bool  // the server sent the whole file
	left     int64 // bytes still expected
}

func (d *download) Read(p []byte) (int, error) {
	d.resp.SetDeadline(time.Now().Add(stallTimeout))
	n, err := d.body.Read(p)
	d.left -= int64(n)
	if d.left <= 0 && (err == nil || err == io.EOF) {
		d.finished = true
	}
	if err == io.EOF {
		d.finished = true
	} else if err != nil {
		d.readErr = err
	}
	return n, err
}

func (d *download) Close() error {
	var err error
	d.once.Do(func() {
		closeErr := d.resp.Close()
		canceled := !d.stop()
		if closeErr != nil || canceled || d.readErr != nil || !d.finished {
			d.c.release(d.conn, errors.New("download ended early"))
		} else {
			d.c.release(d.conn, nil)
		}
		if d.finished && closeErr != nil {
			err = wrap(closeErr, "download", "")
		}
	})
	return err
}

func (c *Client) GetFrom(ctx context.Context, p string, offset int64) (io.ReadCloser, int64, error) {
	for try := 0; ; try++ {
		body, size, err := c.getFrom(ctx, p, offset)
		if err == nil || !broken(err) || try == 1 || ctx.Err() != nil {
			return body, size, err
		}
	}
}

func (c *Client) getFrom(ctx context.Context, p string, offset int64) (io.ReadCloser, int64, error) {
	conn, err := c.acquire(ctx)
	if err != nil {
		return nil, 0, err
	}
	st, err := c.statOn(conn, p)
	if err == nil && (st.IsDir || st.Unsupported) {
		err = fmt.Errorf("%s is not a regular file on the FTP server", p)
	}
	if err == nil && offset > st.Size {
		err = errors.New("the server file is shorter than the saved download")
	}
	if err != nil {
		c.release(conn, err)
		return nil, 0, err
	}
	if offset == st.Size && offset > 0 {
		c.release(conn, nil)
		return io.NopCloser(strings.NewReader("")), st.Size, nil
	}
	skip := int64(0)
	resp, err := conn.RetrFrom(p, uint64(offset))
	if err != nil && offset > 0 && !broken(err) {
		// No REST: read from the start and drop the bytes already saved.
		skip = offset
		resp, err = conn.Retr(p)
	}
	if err != nil {
		c.release(conn, err)
		return nil, 0, wrap(err, "download of", p)
	}
	d := &download{c: c, conn: conn, resp: resp, body: remote.LimitReader(ctx, resp, c.download), left: st.Size - offset + skip}
	d.stop = context.AfterFunc(ctx, func() { resp.SetDeadline(time.Now()) })
	if skip > 0 {
		if _, err := io.CopyN(io.Discard, d, skip); err != nil {
			d.Close()
			return nil, 0, wrap(err, "download of", p)
		}
	}
	return d, st.Size, nil
}

func (c *Client) Mkcol(ctx context.Context, p string) error {
	return c.do(ctx, func(conn *ftp.ServerConn) error {
		err := conn.MakeDir(p)
		if err != nil && !broken(err) {
			if st, statErr := c.statOn(conn, p); statErr == nil && st.IsDir {
				return nil
			}
		}
		return wrap(err, "MKD", p)
	})
}

func (c *Client) MkcolAll(ctx context.Context, p string) error {
	p = path.Clean("/" + p)
	if p == "/" {
		return nil
	}
	st, err := c.Stat(ctx, p)
	if err == nil {
		if !st.IsDir {
			return fmt.Errorf("%s is not a directory on the FTP server", p)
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

// Move renames src to dst, replacing a file at dst. Servers that refuse to
// rename over a file get the old copy removed first.
func (c *Client) Move(ctx context.Context, src, dst string) error {
	return c.do(ctx, func(conn *ftp.ServerConn) error {
		err := conn.Rename(src, dst)
		if err == nil || broken(err) {
			return wrap(err, "rename to", dst)
		}
		st, statErr := c.statOn(conn, dst)
		if statErr != nil || st.IsDir {
			return wrap(err, "rename to", dst)
		}
		if err := conn.Delete(dst); err != nil {
			return wrap(err, "DELE", dst)
		}
		return wrap(conn.Rename(src, dst), "rename to", dst)
	})
}

// MoveNew renames src to dst only when nothing exists at dst.
func (c *Client) MoveNew(ctx context.Context, src, dst string) error {
	return c.do(ctx, func(conn *ftp.ServerConn) error {
		if _, err := c.statOn(conn, dst); err == nil {
			return fmt.Errorf("%s already exists on the FTP server", dst)
		} else if !errors.Is(err, remote.ErrNotFound) {
			return err
		}
		return wrap(conn.Rename(src, dst), "rename to", dst)
	})
}

func (c *Client) Delete(ctx context.Context, p string) error {
	return c.do(ctx, func(conn *ftp.ServerConn) error {
		st, err := c.statOn(conn, p)
		if errors.Is(err, remote.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if st.IsDir {
			err = wrap(conn.RemoveDir(p), "RMD", p)
		} else {
			err = wrap(conn.Delete(p), "DELE", p)
		}
		if err != nil && !broken(err) {
			if _, statErr := c.statOn(conn, p); errors.Is(statErr, remote.ErrNotFound) {
				return nil
			}
		}
		return err
	})
}
