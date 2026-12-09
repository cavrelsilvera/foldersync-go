package dav

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// connectProxy is an HTTP proxy that only tunnels with CONNECT and wants
// the given Basic credentials.
func connectProxy(t *testing.T, user, pass string) (*Proxy, func() []string) {
	var mu sync.Mutex
	var auths []string
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Proxy-Authorization"))
		mu.Unlock()
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Proxy-Authorization") != want {
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		upstream, err := net.Dial("tcp", r.Host)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		client, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			upstream.Close()
			return
		}
		io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n")
		go func() { io.Copy(upstream, client); upstream.Close() }()
		io.Copy(client, upstream)
		client.Close()
	}))
	t.Cleanup(server.Close)
	u, _ := url.Parse(server.URL)
	port, _ := strconv.Atoi(u.Port())
	seen := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), auths...)
	}
	return &Proxy{Host: u.Hostname(), Port: port, User: user, Pass: pass}, seen
}

func davServer(t *testing.T) *httptest.Server {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMultiStatus)
		io.WriteString(w, `<multistatus xmlns="DAV:"><response><href>/</href>`+collection+`</response></multistatus>`)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestManualProxyTunnelsWithCredentials(t *testing.T) {
	server := davServer(t)
	proxy, auths := connectProxy(t, "proxyuser", "proxy secret")
	client, err := NewWith(server.URL, "", "", TLSOptions{Pin: Fingerprint(server.Certificate()), Proxy: proxy})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.Stat(context.Background(), "/"); err != nil {
		t.Fatal(err)
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("proxyuser:proxy secret"))
	if got := auths(); len(got) == 0 || got[0] != want {
		t.Fatalf("the proxy did not receive the credentials: %q", got)
	}

	d := Diagnose(context.Background(), server.URL, "", "", TLSOptions{Pin: Fingerprint(server.Certificate()), Proxy: proxy})
	if !d.OK || d.Steps[1].Name != "Proxy" || !strings.Contains(d.Steps[1].Detail, "(manual)") {
		t.Fatalf("unexpected connection test: %+v", d)
	}
}

func TestProxyRejectsCredentials(t *testing.T) {
	server := davServer(t)
	proxy, _ := connectProxy(t, "proxyuser", "right")
	proxy.Pass = "wrong"
	client, err := NewWith(server.URL, "", "", TLSOptions{Pin: Fingerprint(server.Certificate()), Proxy: proxy})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, err = client.Stat(context.Background(), "/")
	var pe *ProxyError
	if !errors.As(err, &pe) || err.Error() != "the proxy rejected the user name or password (407)" {
		t.Fatalf("expected a 407 proxy error, got %v", err)
	}
	d := Diagnose(context.Background(), server.URL, "", "", TLSOptions{Pin: Fingerprint(server.Certificate()), Proxy: proxy})
	if d.OK || !strings.Contains(d.Error, "Proxy tunnel: the proxy rejected the user name or password (407)") {
		t.Fatalf("unexpected connection test: %+v", d)
	}
}

func TestUnreachableProxyIsNamed(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	server := davServer(t)
	client, err := NewWith(server.URL, "", "", TLSOptions{Pin: Fingerprint(server.Certificate()),
		Proxy: &Proxy{Host: "127.0.0.1", Port: port}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, err = client.Stat(context.Background(), "/")
	if err == nil || !strings.Contains(err.Error(), "the proxy 127.0.0.1:"+strconv.Itoa(port)) {
		t.Fatalf("expected the proxy to be named, got %v", err)
	}
}

func TestWinProxyFor(t *testing.T) {
	for _, c := range []struct{ server, override, host, want string }{
		{"proxy:8080", "", "nas.example.com", "proxy:8080"},
		{"http://proxy:8080", "", "nas.example.com", "proxy:8080"},
		{"http=web:80;https=secure:8443;ftp=f:21", "", "nas.example.com", "secure:8443"},
		{"http=web:80", "", "nas.example.com", ""},
		{"HTTPS=secure:8443", "", "nas.example.com", "secure:8443"},
		{"proxy:8080", "<local>", "nas", ""},
		{"proxy:8080", "<local>", "nas.example.com", "proxy:8080"},
		{"proxy:8080", "*.example.com;10.*", "NAS.Example.com", ""},
		{"proxy:8080", "*.example.com;10.*", "10.1.2.3", ""},
		{"proxy:8080", "*.example.com; 10.*", "dsm.cavscomp.com", "proxy:8080"},
		{"proxy:8080", "https://nas.example.com", "nas.example.com", ""},
		{"proxy:8080", "http://nas.example.com", "nas.example.com", "proxy:8080"},
		{"proxy:8080", "nas.example.com:5006", "nas.example.com:5006", ""},
		{"proxy:8080", "*.example.com", "nas.example.com:5006", ""},
		{"proxy:8080", "nas.example.com:5005", "nas.example.com:5006", "proxy:8080"},
		{"", "", "nas.example.com", ""},
	} {
		if got := winProxyFor(c.server, c.override, c.host); got != c.want {
			t.Errorf("winProxyFor(%q, %q, %q) = %q, want %q", c.server, c.override, c.host, got, c.want)
		}
	}
}

func TestTunnelHeaderUsesEnvironmentCredentials(t *testing.T) {
	env, _ := url.Parse("http://envuser:env%20pass@proxy.example.test:3128")
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("envuser:env pass"))
	if got := tunnelHeader(nil, env).Get("Proxy-Authorization"); got != want {
		t.Fatalf("environment proxy credentials not sent: %q", got)
	}
	manual := &Proxy{Host: "proxy.example.test", Port: 3128, User: "me", Pass: "mine"}
	want = "Basic " + base64.StdEncoding.EncodeToString([]byte("me:mine"))
	if got := tunnelHeader(manual, env).Get("Proxy-Authorization"); got != want {
		t.Fatalf("the manual setting must win: %q", got)
	}
	if hdr := tunnelHeader(nil, &url.URL{Scheme: "http", Host: "proxy:3128"}); hdr != nil {
		t.Fatalf("no credentials expected: %v", hdr)
	}
}
