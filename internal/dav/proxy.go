package dav

import (
	"bufio"
	"context"
	"encoding/base64"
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
)

// Proxy sends WebDAV traffic through an HTTP proxy with CONNECT.
type Proxy struct {
	System     bool // the Windows proxy of the current user; the environment on Linux
	Host       string
	Port       int
	User, Pass string
}

// proxyFunc picks the proxy for a request. Without a setting the
// HTTPS_PROXY environment applies, as in earlier versions.
func proxyFunc(p *Proxy) func(*http.Request) (*url.URL, error) {
	switch {
	case p == nil:
		return http.ProxyFromEnvironment
	case p.System:
		return systemProxy
	}
	return http.ProxyURL(&url.URL{Scheme: "http", Host: net.JoinHostPort(p.Host, strconv.Itoa(p.Port))})
}

func connectHeader(p *Proxy) http.Header {
	if p == nil || p.System || p.User == "" {
		return nil
	}
	auth := base64.StdEncoding.EncodeToString([]byte(p.User + ":" + p.Pass))
	return http.Header{"Proxy-Authorization": {"Basic " + auth}}
}

func proxyKind(p *Proxy) string {
	switch {
	case p == nil:
		return "HTTPS_PROXY environment"
	case p.System:
		return "Windows system proxy"
	}
	return "manual"
}

// ProxyError is a proxy that did not open the tunnel to the server.
type ProxyError struct {
	Proxy string
	Code  int
}

func (e *ProxyError) Error() string {
	if e.Code == http.StatusProxyAuthRequired {
		return "the proxy rejected the user name or password (407)"
	}
	return fmt.Sprintf("the proxy %s did not open a connection to the server (HTTP %d)", e.Proxy, e.Code)
}

func proxyResponse(_ context.Context, proxy *url.URL, _ *http.Request, resp *http.Response) error {
	if resp.StatusCode != http.StatusOK {
		return &ProxyError{proxy.Host, resp.StatusCode}
	}
	return nil
}

// tunnelHeader adds the credentials of the proxy URL itself, which
// net/http also sends, when the setting has none of its own.
func tunnelHeader(p *Proxy, proxy *url.URL) http.Header {
	if hdr := connectHeader(p); hdr != nil || proxy.User == nil {
		return hdr
	}
	pass, _ := proxy.User.Password()
	return connectHeader(&Proxy{User: proxy.User.Username(), Pass: pass})
}

// connectTunnel asks the proxy on conn for a tunnel to target.
func connectTunnel(ctx context.Context, conn net.Conn, target, proxy string, hdr http.Header) error {
	if hdr == nil {
		hdr = http.Header{}
	}
	req := &http.Request{Method: "CONNECT", URL: &url.URL{Opaque: target}, Host: target, Header: hdr}
	deadline := time.Now().Add(15 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	conn.SetDeadline(deadline)
	defer conn.SetDeadline(time.Time{})
	stop := context.AfterFunc(ctx, func() { conn.SetDeadline(time.Now()) })
	defer stop()
	if err := req.Write(conn); err != nil {
		return err
	}
	// The proxy sends nothing after its answer until the TLS handshake starts.
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var ne net.Error
	switch {
	case err == nil:
	case errors.As(err, &ne):
		return Explain(err, "the proxy "+proxy)
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		return fmt.Errorf("the proxy %s closed the connection without an answer", proxy)
	default:
		// Not quoted: a parse error can repeat what the proxy sent.
		return fmt.Errorf("the proxy %s did not answer as an HTTP proxy", proxy)
	}
	if resp.StatusCode != http.StatusOK {
		return &ProxyError{proxy, resp.StatusCode}
	}
	return nil
}

// winProxyFor returns the host:port the WinINET settings use for HTTPS to
// hostport, or "" for a direct connection. server is ProxyServer, either
// "host:port" for every protocol or "http=h:p;https=h:p"; override is
// ProxyOverride, a list of host patterns and <local>.
func winProxyFor(server, override, hostport string) string {
	hostport = strings.ToLower(hostport)
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	for _, b := range strings.Split(override, ";") {
		b = strings.ToLower(strings.TrimSpace(b))
		if b == "<local>" && !strings.Contains(host, ".") {
			return ""
		}
		if strings.HasPrefix(b, "http://") {
			continue // applies to plain HTTP only
		}
		b = strings.TrimPrefix(b, "https://")
		if b == "" {
			continue
		}
		if ok, _ := path.Match(b, host); ok {
			return ""
		}
		if ok, _ := path.Match(b, hostport); ok {
			return ""
		}
	}
	server = strings.TrimSpace(server)
	if !strings.Contains(server, "=") {
		return stripScheme(server)
	}
	for _, part := range strings.Split(server, ";") {
		if k, v, ok := strings.Cut(part, "="); ok && strings.EqualFold(strings.TrimSpace(k), "https") {
			return stripScheme(strings.TrimSpace(v))
		}
	}
	return ""
}

func stripScheme(s string) string {
	return strings.TrimPrefix(strings.TrimPrefix(s, "http://"), "https://")
}
