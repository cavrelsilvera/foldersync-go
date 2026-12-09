package core

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/net/webdav"

	"foldersync/internal/config"
	"foldersync/internal/dav"
	"foldersync/internal/store"
)

func TestServerUnavailableClassification(t *testing.T) {
	a, err := Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	pair := config.Pair{ID: "p1", Remote: "/follow-me/AI-Chrome"}
	root := func(code int) error {
		return fmt.Errorf("cannot open remote folder %s: %w", pair.Remote, &dav.StatusError{Method: "PROPFIND", Path: pair.Remote, Code: code})
	}
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"no error", nil, false},
		{"connection refused", fmt.Errorf("PROPFIND: %w", refused), true},
		{"DNS failure", &net.DNSError{Err: "no such host", Name: "dsm.example"}, true},
		{"TLS alert", fmt.Errorf("handshake: %w", tls.AlertError(40)), true},
		{"HTTP 503", root(503), true},
		{"HTTP 502 on a file", &dav.StatusError{Method: "GET", Path: "/follow-me/AI-Chrome/a.txt", Code: 502}, true},
		{"HTTP 429", &dav.StatusError{Method: "PUT", Path: "/x", Code: 429}, true},
		{"HTTP 408", &dav.StatusError{Method: "PUT", Path: "/x", Code: 408}, true},
		{"HTTP 405 on a root that never synced", root(405), false},
		{"HTTP 403 on a file", &dav.StatusError{Method: "PUT", Path: "/follow-me/AI-Chrome/a.txt", Code: 403}, false},
		{"other error", errors.New("the local folder is missing"), false},
	}
	for _, c := range cases {
		if got := a.serverUnavailable(pair, c.err); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	if err := a.db.Put(pair.ID, "a.txt", store.Rec{}); err != nil {
		t.Fatal(err)
	}
	if !a.serverUnavailable(pair, root(405)) || !a.serverUnavailable(pair, root(404)) {
		t.Error("a 4xx on a remote folder that synced before must count as the server starting up")
	}
	if a.serverUnavailable(pair, &dav.StatusError{Method: "PROPFIND", Path: "/other", Code: 405}) {
		t.Error("a 4xx on another folder is not about the server being down")
	}
}

func TestRetryBackoffSequence(t *testing.T) {
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 5 * time.Minute, 5 * time.Minute}
	for attempt, d := range want {
		if got := retryDelay(attempt); got != d {
			t.Errorf("attempt %d: got %v, want %v", attempt, got, d)
		}
	}
}

// outageServer is a WebDAV server that answers 503 while down is set.
type outageServer struct {
	srv      *httptest.Server
	dir      string
	down     atomic.Bool
	requests atomic.Int64
}

func newOutageServer(t *testing.T) *outageServer {
	t.Helper()
	o := &outageServer{dir: t.TempDir()}
	h := &webdav.Handler{FileSystem: webdav.Dir(o.dir), LockSystem: webdav.NewMemLS()}
	o.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o.requests.Add(1)
		if o.down.Load() {
			http.Error(w, "starting up", http.StatusServiceUnavailable)
			return
		}
		if u, p, ok := r.BasicAuth(); !ok || u != "user" || p != "pass" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(o.srv.Close)
	return o
}

func fastRetries(t *testing.T) {
	delays, tick := retryDelays, retryTick
	retryDelays = []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 300 * time.Millisecond}
	retryTick = 20 * time.Millisecond
	t.Cleanup(func() { retryDelays, retryTick = delays, tick })
}

// manualPairApp has one pair with automatic sync off and the worker started
// without automatic sync, like a pair the user only syncs by hand.
func manualPairApp(t *testing.T, o *outageServer) (*App, config.Pair, string) {
	t.Helper()
	a, err := Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	password := "pass"
	id, err := a.SaveWebDAV(ServerInput{URL: o.srv.URL, Username: "user", Password: &password, Pinned: dav.Fingerprint(o.srv.Certificate())})
	if err != nil {
		t.Fatal(err)
	}
	local := t.TempDir()
	pair, err := a.SavePair(config.Pair{Name: "AI-Chrome", Local: local, Remote: "/", ConnectionID: id, Direction: config.DirUpload})
	if err != nil {
		t.Fatal(err)
	}
	a.Start()
	return a, pair, local
}

func waitStatus(t *testing.T, a *App, id, what string, ok func(PairStatus) bool) PairStatus {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if st, found := pairStatus(a, id); found && ok(st) {
			return st
		}
	}
	st, _ := pairStatus(a, id)
	t.Fatalf("timed out waiting for %s: %+v", what, st)
	return st
}

func TestManualPairIsRetriedAfterAnOutage(t *testing.T) {
	fastRetries(t)
	o := newOutageServer(t)
	a, pair, local := manualPairApp(t, o)
	if err := os.WriteFile(filepath.Join(local, "report.txt"), []byte("after the outage"), 0o600); err != nil {
		t.Fatal(err)
	}
	o.down.Store(true)
	if err := a.SyncNow(pair.ID, false); err != nil {
		t.Fatal(err)
	}
	st := waitStatus(t, a, pair.ID, "a retry to be scheduled", func(s PairStatus) bool { return !s.RetryAt.IsZero() })
	if st.LastError == "" || st.RetryTried.IsZero() {
		t.Fatalf("the failed run did not keep its error and time: %+v", st)
	}
	// Retries keep checking while the server is down, without new runs.
	before := o.requests.Load()
	waitStatus(t, a, pair.ID, "more checks", func(PairStatus) bool { return o.requests.Load() >= before+2 })
	if _, err := os.Stat(filepath.Join(o.dir, "report.txt")); err == nil {
		t.Fatal("uploaded while the server was down")
	}

	o.down.Store(false)
	waitStatus(t, a, pair.ID, "the retry to sync", func(s PairStatus) bool {
		return s.RetryAt.IsZero() && s.LastError == "" && !s.LastEnd.IsZero() && !s.Running
	})
	if data, err := os.ReadFile(filepath.Join(o.dir, "report.txt")); err != nil || string(data) != "after the outage" {
		t.Fatalf("the file was not uploaded after the server came back: %q, %v", data, err)
	}
	restored := 0
	for _, e := range a.Logs(0) {
		if strings.HasPrefix(e.Msg, "Connection restored") {
			restored++
		}
	}
	if restored != 1 {
		t.Fatalf("want one connection restored line, got %d", restored)
	}
}

func TestRetriesStopForInactivePausedOrRemovedPairs(t *testing.T) {
	for _, stop := range []string{"inactive", "pause", "remove", "other error"} {
		t.Run(stop, func(t *testing.T) {
			fastRetries(t)
			o := newOutageServer(t)
			a, pair, _ := manualPairApp(t, o)
			o.down.Store(true)
			if err := a.SyncNow(pair.ID, false); err != nil {
				t.Fatal(err)
			}
			waitStatus(t, a, pair.ID, "a retry to be scheduled", func(s PairStatus) bool { return !s.RetryAt.IsZero() })
			switch stop {
			case "inactive":
				if err := a.SetDisabled(pair.ID, true); err != nil {
					t.Fatal(err)
				}
			case "pause":
				a.SetSyncPaused(true)
			case "remove":
				if err := a.DeletePair(pair.ID); err != nil {
					t.Fatal(err)
				}
			case "other error":
				o.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					o.requests.Add(1)
					w.WriteHeader(http.StatusForbidden)
				})
				o.down.Store(false)
				if err := a.RetryNow(pair.ID); err != nil {
					t.Fatal(err)
				}
			}
			deadline := time.Now().Add(5 * time.Second)
			for {
				a.mu.Lock()
				pending := a.retry[pair.ID] != nil
				a.mu.Unlock()
				if !pending {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the retry kept going")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if st, ok := pairStatus(a, pair.ID); ok && !st.RetryAt.IsZero() {
				t.Fatalf("the card still shows a retry: %+v", st)
			}
			settled := o.requests.Load()
			time.Sleep(500 * time.Millisecond)
			if got := o.requests.Load(); got != settled {
				t.Fatalf("%d more requests after the retries stopped", got-settled)
			}
		})
	}
}

func pairStatus(a *App, id string) (PairStatus, bool) {
	for _, v := range a.PairViews() {
		if v.ID == id {
			return v.Status, true
		}
	}
	return PairStatus{}, false
}
