// Package dav is a small WebDAV client that only speaks HTTPS.
package dav

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"foldersync/internal/remote"
)

var ErrNotFound = remote.ErrNotFound

// StatusError is an unexpected HTTP status from the server.
type StatusError struct {
	Method, Path string
	Code         int
}

func (e *StatusError) Error() string {
	if e.Method == "PROPFIND" && e.Code == http.StatusOK {
		return fmt.Sprintf("the server returned HTTP 200 for %s without a WebDAV listing", e.Path)
	}
	switch e.Code {
	case 401:
		return "the server rejected the user name or password (401)"
	case 403:
		return fmt.Sprintf("the server denied access to %s (403)", e.Path)
	case 507:
		return "the server is out of space (507)"
	}
	return fmt.Sprintf("%s %s: HTTP %d", e.Method, e.Path, e.Code)
}

// Is makes a 401 match remote.ErrAuthFailed. A 403 is left out: it usually
// means no permission on one folder, not a wrong password.
func (e *StatusError) Is(target error) bool {
	return target == remote.ErrAuthFailed && e.Code == http.StatusUnauthorized
}

// ShareError is a 405 or 501 on a path below the root: the server does not
// serve that path over WebDAV, often because its shared folder is missing.
type ShareError struct {
	*StatusError
	Share  string
	Listed bool // the share appears in the root listing
}

func (e *ShareError) Error() string {
	if !e.Listed {
		return fmt.Sprintf("the shared folder %q is not available over WebDAV on this server (HTTP %d). "+
			"It may not be mounted after a server restart (encrypted shared folders need a manual mount in DSM), "+
			"or WebDAV access to it is off. FolderSync keeps checking", e.Share, e.Code)
	}
	return fmt.Sprintf("%s is not served over WebDAV (HTTP %d). Check that the folder exists and that "+
		"the account has WebDAV permission for the shared folder %q", e.Path, e.Code, e.Share)
}

func (e *ShareError) Unwrap() error { return e.StatusError }

// shareError reads the root listing to tell a missing share from a path the
// server does not serve. Without that listing it returns se unchanged.
func (c *Client) shareError(ctx context.Context, se *StatusError) error {
	rel := strings.Trim(path.Clean("/"+se.Path), "/")
	if rel == "" {
		return se
	}
	share, _, _ := strings.Cut(rel, "/")
	root, err := c.propfind(ctx, "/", "1")
	if err != nil {
		return se
	}
	listed := false
	for _, e := range root {
		if strings.EqualFold(e.Path, "/"+share) {
			listed = true
		}
	}
	return &ShareError{StatusError: se, Share: share, Listed: listed}
}

type Entry = remote.Entry

func NormVersion(v string) string { return remote.NormVersion(v) }

type Client struct {
	base       *url.URL
	user, pass string
	hc         *http.Client
	proxied    bool // a proxy setting, not only the environment
	upload     *remote.Limiter
	download   *remote.Limiter
}

var _ remote.Limited = (*Client)(nil)

// SetLimiters paces the uploads and downloads of this client. Call it before
// the first transfer. A nil limiter leaves that direction at full bandwidth.
func (c *Client) SetLimiters(upload, download *remote.Limiter) {
	c.upload, c.download = upload, download
}

// Fingerprint returns the hex SHA-256 of a certificate.
func Fingerprint(c *x509.Certificate) string {
	s := sha256.Sum256(c.Raw)
	return hex.EncodeToString(s[:])
}

func normPin(p string) string {
	return strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(p))
}

// TLSOptions controls how the client checks the server certificate.
type TLSOptions struct {
	Pin          string // hex SHA-256 of the one approved certificate; empty = system trust
	AllowExpired bool   // with a pin: accept that certificate outside its validity dates
	// OnCert, when set, receives the server certificate of every new connection.
	OnCert func(*x509.Certificate)
	Proxy  *Proxy // nil: the HTTPS_PROXY environment
}

func tlsConfig(o TLSOptions) *tls.Config {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	pin := normPin(o.Pin)
	if pin != "" {
		// The user approved one exact certificate. The chain check is replaced
		// by a comparison against that certificate; anything else fails.
		cfg.InsecureSkipVerify = true
	}
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return errors.New("the server sent no certificate")
		}
		leaf := cs.PeerCertificates[0]
		if pin != "" {
			if Fingerprint(leaf) != pin {
				return ErrPinMismatch
			}
			if !o.AllowExpired {
				if now := time.Now(); now.After(leaf.NotAfter) {
					return &CertDateError{Expired: true, Date: leaf.NotAfter}
				} else if now.Before(leaf.NotBefore) {
					return &CertDateError{Date: leaf.NotBefore}
				}
			}
		}
		if o.OnCert != nil {
			o.OnCert(leaf)
		}
		return nil
	}
	return cfg
}

// ErrPinMismatch means the server presents another certificate than the approved one.
var ErrPinMismatch = errors.New("the server presents a different certificate than the one you approved. If you renewed it on the server, run Test connection and approve the new one")

// CertDateError means the approved certificate is outside its validity dates.
type CertDateError struct {
	Expired bool
	Date    time.Time
}

func (e *CertDateError) Error() string {
	if e.Expired {
		return "the server certificate expired on " + e.Date.Local().Format("2 Jan 2006") + ". Renew it on the server, then run Test connection"
	}
	return "the server certificate is not valid before " + e.Date.Local().Format("2 Jan 2006") + ". Check the clock of this machine and of the server"
}

// ParseURL accepts only https URLs.
func ParseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, errors.New("the server address is not a valid URL")
	}
	if u.Scheme != "https" {
		return nil, errors.New("the server address must start with https://")
	}
	if u.Host == "" {
		return nil, errors.New("the server address has no host name")
	}
	u.User, u.RawQuery, u.Fragment = nil, "", ""
	return u, nil
}

// New makes a client that trusts the system authorities, or the pinned certificate.
func New(rawURL, user, pass, pin string) (*Client, error) {
	return NewWith(rawURL, user, pass, TLSOptions{Pin: pin})
}

func NewWith(rawURL, user, pass string, o TLSOptions) (*Client, error) {
	u, err := ParseURL(rawURL)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		Proxy:                 proxyFunc(o.Proxy),
		ProxyConnectHeader:    connectHeader(o.Proxy),
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:       tlsConfig(o),
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 120 * time.Second,
		IdleConnTimeout:       60 * time.Second,
		MaxIdleConnsPerHost:   4,
	}
	if o.Proxy != nil {
		tr.OnProxyConnectResponse = proxyResponse
	}
	return &Client{base: u, user: user, pass: pass, hc: &http.Client{
		Transport: tr,
		// A redirect could leave HTTPS or leave the server, so none is followed.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, proxied: o.Proxy != nil}, nil
}

func (c *Client) Close() { c.hc.CloseIdleConnections() }

func (c *Client) url(p string, dir bool) string {
	u := *c.base
	u.Path = path.Join("/", c.base.Path, p)
	if dir && !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	u.RawPath = ""
	return u.String()
}

func (c *Client) do(ctx context.Context, method, p string, dir bool, body io.Reader, size int64, hdr map[string]string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.url(p, dir), body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.ContentLength = size
		if size == 0 {
			req.Body = http.NoBody
		}
	}
	req.SetBasicAuth(c.user, c.pass)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.hc.Do(req)
	var op *net.OpError
	if err != nil && c.proxied && errors.As(err, &op) && op.Op == "proxyconnect" {
		host := "the proxy"
		if u, _ := c.hc.Transport.(*http.Transport).Proxy(req); u != nil {
			host += " " + u.Host
		}
		return nil, Explain(op.Err, host)
	}
	if err != nil {
		return nil, Explain(err, c.base.Host)
	}
	return resp, nil
}

func drain(resp *http.Response) {
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
}

type msResponse struct {
	Href      string `xml:"DAV: href"`
	Propstats []struct {
		Status string `xml:"DAV: status"`
		Prop   struct {
			Type *struct {
				Collection *struct{} `xml:"DAV: collection"`
			} `xml:"DAV: resourcetype"`
			Length   *string `xml:"DAV: getcontentlength"`
			Modified *string `xml:"DAV: getlastmodified"`
			ETag     *string `xml:"DAV: getetag"`
			Stamp    *string `xml:"urn:foldersync mtime"`
		} `xml:"DAV: prop"`
	} `xml:"DAV: propstat"`
}

const propfindBody = `<?xml version="1.0" encoding="utf-8"?><D:propfind xmlns:D="DAV:"><D:prop><D:resourcetype/><D:getcontentlength/><D:getlastmodified/><D:getetag/><f:mtime xmlns:f="urn:foldersync"/></D:prop></D:propfind>`

func (c *Client) propfind(ctx context.Context, p string, depth string) ([]Entry, error) {
	return c.propfindAs(ctx, p, depth, depth == "1")
}

func (c *Client) propfindAs(ctx context.Context, p string, depth string, slash bool) ([]Entry, error) {
	resp, err := c.do(ctx, "PROPFIND", p, slash, strings.NewReader(propfindBody), int64(len(propfindBody)),
		map[string]string{"Depth": depth, "Content-Type": "application/xml"})
	if err != nil {
		return nil, err
	}
	defer drain(resp)
	if (resp.StatusCode == 301 || resp.StatusCode == 302) && !slash {
		// Some servers answer a folder path without the trailing slash this way.
		return c.propfindAs(ctx, p, depth, true)
	}
	if resp.StatusCode == 404 {
		return nil, ErrNotFound
	}
	statusErr := &StatusError{"PROPFIND", p, resp.StatusCode}
	if resp.StatusCode == 405 || resp.StatusCode == 501 {
		return nil, c.shareError(ctx, statusErr)
	}
	if resp.StatusCode != http.StatusMultiStatus && resp.StatusCode != http.StatusOK {
		return nil, statusErr
	}
	dec := xml.NewDecoder(resp.Body)
	root, err := listingRoot(dec)
	if err != nil {
		// Some gateways return 200 for valid DAV XML. A login page or any
		// other response must not be interpreted as an empty directory.
		if resp.StatusCode == http.StatusOK {
			return nil, statusErr
		}
		return nil, err
	}
	var out []Entry
	basePrefix := path.Join("/", c.base.Path)
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("the server sent a listing that cannot be read: %w", err)
		}
		if end, ok := tok.(xml.EndElement); ok && end.Name == root {
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if se.Name.Local != "response" || se.Name.Space != "DAV:" {
			if err := dec.Skip(); err != nil {
				return nil, fmt.Errorf("the server sent a listing that cannot be read: %w", err)
			}
			continue
		}
		var r msResponse
		if err := dec.DecodeElement(&r, &se); err != nil {
			return nil, fmt.Errorf("the server sent a listing that cannot be read: %w", err)
		}
		hu, err := url.Parse(strings.TrimSpace(r.Href))
		if err != nil {
			continue
		}
		full := path.Clean("/" + hu.Path)
		rel := full
		if basePrefix != "/" {
			if full != basePrefix && !strings.HasPrefix(full, basePrefix+"/") {
				continue
			}
			rel = strings.TrimPrefix(full, basePrefix)
			if rel == "" {
				rel = "/"
			}
		}
		e := Entry{Path: rel, Name: path.Base(rel)}
		for _, ps := range r.Propstats {
			if !strings.Contains(ps.Status, " 200") {
				continue
			}
			if ps.Prop.Type != nil {
				e.IsDir = ps.Prop.Type.Collection != nil
			}
			if ps.Prop.Length != nil {
				e.Size, _ = strconv.ParseInt(strings.TrimSpace(*ps.Prop.Length), 10, 64)
			}
			if ps.Prop.Modified != nil {
				if t, err := http.ParseTime(strings.TrimSpace(*ps.Prop.Modified)); err == nil {
					e.ModTime = t
				}
			}
			if ps.Prop.ETag != nil {
				e.ETag = strings.TrimSpace(*ps.Prop.ETag)
			}
			if ps.Prop.Stamp != nil {
				e.Stamp = strings.TrimSpace(*ps.Prop.Stamp)
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func listingRoot(dec *xml.Decoder) (xml.Name, error) {
	for {
		token, err := dec.Token()
		if err != nil {
			return xml.Name{}, fmt.Errorf("the server did not send a readable WebDAV listing: %w", err)
		}
		if root, ok := token.(xml.StartElement); ok {
			if root.Name == (xml.Name{Space: "DAV:", Local: "multistatus"}) {
				return root.Name, nil
			}
			return xml.Name{}, errors.New("the server response is missing the WebDAV multistatus listing")
		}
	}
}

// List returns the direct children of a folder.
func (c *Client) List(ctx context.Context, dir string) ([]Entry, error) {
	all, err := c.listProperties(ctx, dir)
	if err != nil {
		return nil, err
	}
	self := path.Clean("/" + dir)
	out := all[:0]
	for _, e := range all {
		if e.Path != self {
			out = append(out, e)
		}
	}
	return out, nil
}

// Repeat interrupted, read-only listings on a fresh connection. The scan
// receives entries only after a complete response.
func (c *Client) listProperties(ctx context.Context, dir string) ([]Entry, error) {
	var err error
	for _, delay := range []time.Duration{0, 200 * time.Millisecond, 600 * time.Millisecond} {
		if delay > 0 {
			c.hc.CloseIdleConnections()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
		}
		var entries []Entry
		entries, err = c.propfind(ctx, dir, "1")
		if err == nil || !interruptedListing(err) {
			return entries, err
		}
	}
	return nil, fmt.Errorf("the WebDAV connection closed before the folder listing finished after retries: %w", err)
}

func interruptedListing(err error) bool {
	var syntax *xml.SyntaxError
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.As(err, &syntax) && syntax.Msg == "unexpected EOF"
}

// Stat returns one entry, or ErrNotFound.
func (c *Client) Stat(ctx context.Context, p string) (Entry, error) {
	all, err := c.propfind(ctx, p, "0")
	if err != nil {
		return Entry{}, err
	}
	if len(all) == 0 {
		return Entry{}, ErrNotFound
	}
	return all[0], nil
}

// Put uploads a file with a modified-time hint for servers that support it.
func (c *Client) Put(ctx context.Context, p string, r io.Reader, size int64, mtime time.Time) error {
	hdr := map[string]string{"Content-Type": "application/octet-stream"}
	if !mtime.IsZero() {
		hdr["X-OC-Mtime"] = strconv.FormatInt(mtime.Unix(), 10)
	}
	resp, err := c.do(ctx, "PUT", p, false, remote.LimitReader(ctx, r, c.upload), size, hdr)
	if err != nil {
		return err
	}
	defer drain(resp)
	if resp.StatusCode/100 != 2 {
		return &StatusError{"PUT", p, resp.StatusCode}
	}
	return nil
}

// SetStamp stores the app's date record on a file. A server that keeps no custom
// properties answers with an error, which the caller treats as "not supported".
func (c *Client) SetStamp(ctx context.Context, p, value string) error {
	var esc strings.Builder
	xml.EscapeText(&esc, []byte(value))
	body := `<?xml version="1.0" encoding="utf-8"?><D:propertyupdate xmlns:D="DAV:" xmlns:f="urn:foldersync"><D:set><D:prop><f:mtime>` +
		esc.String() + `</f:mtime></D:prop></D:set></D:propertyupdate>`
	resp, err := c.do(ctx, "PROPPATCH", p, false, strings.NewReader(body), int64(len(body)), map[string]string{"Content-Type": "application/xml"})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != 207 && resp.StatusCode/100 != 2 {
		return &StatusError{"PROPPATCH", p, resp.StatusCode}
	}
	if resp.StatusCode == 207 && !strings.Contains(string(b), " 200") {
		return &StatusError{"PROPPATCH", p, 403}
	}
	return nil
}

// Get opens a file for download. The caller closes the body.
func (c *Client) Get(ctx context.Context, p string) (io.ReadCloser, int64, error) {
	resp, err := c.do(ctx, "GET", p, false, nil, 0, map[string]string{"Accept-Encoding": "identity"})
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode == 404 {
		drain(resp)
		return nil, 0, ErrNotFound
	}
	if resp.StatusCode != 200 {
		drain(resp)
		return nil, 0, &StatusError{"GET", p, resp.StatusCode}
	}
	if c.download == nil {
		return resp.Body, resp.ContentLength, nil
	}
	return struct {
		io.Reader
		io.Closer
	}{remote.LimitReader(ctx, resp.Body, c.download), resp.Body}, resp.ContentLength, nil
}

// Mkcol creates one folder. An existing folder is not an error.
func (c *Client) Mkcol(ctx context.Context, p string) error {
	resp, err := c.do(ctx, "MKCOL", p, true, nil, 0, nil)
	if err != nil {
		return err
	}
	defer drain(resp)
	if resp.StatusCode/100 == 2 || resp.StatusCode == 405 {
		return nil
	}
	return &StatusError{"MKCOL", p, resp.StatusCode}
}

// MkcolAll creates a folder and its missing parents.
func (c *Client) MkcolAll(ctx context.Context, p string) error {
	p = path.Clean("/" + p)
	if p == "/" {
		return nil
	}
	if e, err := c.Stat(ctx, p); err == nil {
		if e.IsDir {
			return nil
		}
		return fmt.Errorf("%s exists on the server as a file, not a folder", p)
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	if err := c.MkcolAll(ctx, path.Dir(p)); err != nil {
		return err
	}
	return c.Mkcol(ctx, p)
}

// Move renames a file or folder, replacing the destination.
func (c *Client) Move(ctx context.Context, src, dst string) error {
	return c.move(ctx, src, dst, "T")
}

// ErrExists means the destination of a move is already there.
var ErrExists = errors.New("the destination already exists on the server")

// MoveNew renames a file or folder and refuses to replace anything.
func (c *Client) MoveNew(ctx context.Context, src, dst string) error {
	return c.move(ctx, src, dst, "F")
}

func (c *Client) move(ctx context.Context, src, dst, overwrite string) error {
	resp, err := c.do(ctx, "MOVE", src, false, nil, 0, map[string]string{
		"Destination": c.url(dst, false), "Overwrite": overwrite})
	if err != nil {
		return err
	}
	defer drain(resp)
	if resp.StatusCode == 404 {
		return ErrNotFound
	}
	if resp.StatusCode == 412 && overwrite == "F" {
		return ErrExists
	}
	if resp.StatusCode/100 != 2 {
		return &StatusError{"MOVE", src, resp.StatusCode}
	}
	return nil
}

// Delete removes a file, or a folder with everything in it.
func (c *Client) Delete(ctx context.Context, p string) error {
	resp, err := c.do(ctx, "DELETE", p, false, nil, 0, nil)
	if err != nil {
		return err
	}
	defer drain(resp)
	if resp.StatusCode/100 == 2 || resp.StatusCode == 404 {
		return nil
	}
	return &StatusError{"DELETE", p, resp.StatusCode}
}

// TLSConfig is the certificate check of o for other transports that use TLS.
// serverName is the host name the certificate must match without a pin.
func TLSConfig(o TLSOptions, serverName string) *tls.Config {
	cfg := tlsConfig(o)
	cfg.ServerName = serverName
	return cfg
}
