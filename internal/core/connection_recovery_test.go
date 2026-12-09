package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func TestLogsConnectionRecoveryOnceAfterFailedQuietSyncs(t *testing.T) {
	e := newEnv(t)
	if err := os.MkdirAll(e.nasPath(""), 0700); err != nil {
		t.Fatal(err)
	}
	handler := e.srv.Config.Handler
	var offline atomic.Bool
	e.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() {
			panic(http.ErrAbortHandler)
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(e.srv.Close)
	app, pair := automaticTestApp(t, e, e.local)
	cfg := app.Config()
	run := func(connected bool) {
		t.Helper()
		offline.Store(!connected)
		sum, err := app.runPair(context.Background(), cfg, pair, automaticSync)
		if (err == nil) != connected || sum.Uploaded+sum.Downloaded != 0 {
			t.Fatalf("sync with connection available=%t returned %+v, %v", connected, sum, err)
		}
	}
	count := func(want int) {
		t.Helper()
		var found int
		for _, entry := range app.Logs(0) {
			if entry.Pair == pair.Name && entry.Level == "info" && strings.HasPrefix(entry.Msg, "Connection restored for Default WebDAV") {
				found++
			}
		}
		if found != want {
			t.Fatalf("got %d recovery entries, want %d", found, want)
		}
	}
	run(true)
	run(false)
	run(false)
	count(0)
	run(true)
	run(true)
	count(1)
	run(false)
	run(true)
	count(2)
}
