package core

import (
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/dav"
	"foldersync/internal/ftps"
	"foldersync/internal/remote"
	"foldersync/internal/store"
)

// Synthetic errors only: these tests start no server.

func TestAuthFailureClassification(t *testing.T) {
	sshRejected := fmt.Errorf("SFTP sign-in failed: %w: %w", remote.ErrAuthFailed,
		errors.New("ssh: handshake failed: ssh: unable to authenticate, attempted methods [none password], no supported methods remain"))
	cases := []struct {
		name string
		err  error
		auth bool
	}{
		{"webdav 401", &dav.StatusError{Method: "PROPFIND", Path: "/", Code: 401}, true},
		{"webdav 401 wrapped", fmt.Errorf("listing: %w", &dav.StatusError{Method: "GET", Path: "/a", Code: 401}), true},
		{"webdav 403", &dav.StatusError{Method: "PROPFIND", Path: "/", Code: 403}, false},
		{"webdav 503", &dav.StatusError{Method: "PROPFIND", Path: "/", Code: 503}, false},
		{"ftp 530 sign-in", &ftps.ReplyError{Op: "sign-in as", Path: "bob", Code: 530, Msg: "Login incorrect."}, true},
		{"ftp 530 other command", &ftps.ReplyError{Op: "STOR", Path: "/a", Code: 530, Msg: "Not logged in."}, false},
		{"ftp 421 sign-in", &ftps.ReplyError{Op: "sign-in as", Path: "bob", Code: 421, Msg: "Too many users"}, false},
		{"ftp bare textproto 530", &textproto.Error{Code: 530, Msg: "Login incorrect."}, false},
		{"sftp rejected", sshRejected, true},
		{"network", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}, false},
		{"nil", nil, false},
	}
	for _, c := range cases {
		if got := IsAuthFailure(c.err); got != c.auth {
			t.Errorf("%s: IsAuthFailure = %v, want %v", c.name, got, c.auth)
		}
		if c.auth && isConnectionFailure(c.err) {
			t.Errorf("%s: an auth failure counts as a lost connection, so a run would retry it", c.name)
		}
	}
}

type authFixture struct {
	app              *App
	dir              string
	first, same, own config.Pair
}

func newAuthFixture(t *testing.T) *authFixture {
	t.Helper()
	dir := t.TempDir()
	app, err := Open(dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	server := func(id, user string) config.Connection {
		return config.Connection{ID: id, Name: id, Protocol: config.ProtocolSFTP,
			SFTP: config.SFTPServer{Address: "files.example.test:22", Username: user}}
	}
	pair := func(id, conn string) config.Pair {
		return config.Pair{ID: id, Name: id, Transport: config.ProtocolSFTP, ConnectionID: conn, AutoSync: true}
	}
	f := &authFixture{app: app, dir: dir, first: pair("first", "c1"), same: pair("same", "c2"), own: pair("own", "c3")}
	err = app.cfg.Update(func(c *config.Config) error {
		// c1 and c2 are two profiles for one account; c3 is another user.
		c.Connections = append(c.Connections, server("c1", "bob"), server("c2", "bob"), server("c3", "alice"))
		c.Pairs = append(c.Pairs, f.first, f.same, f.own)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *authFixture) picks(t *testing.T) map[string]bool {
	t.Helper()
	f.app.mu.Lock()
	defer f.app.mu.Unlock()
	pairs := f.app.cfg.Get().Pairs
	picked := map[string]bool{}
	for range pairs {
		p := f.app.pickAutomatic(pairs, time.Now(), time.Minute)
		if p == nil {
			break
		}
		picked[p.ID] = true
		f.app.st(p.ID).LastEnd = time.Now() // not due again this round
	}
	for _, p := range pairs {
		f.app.st(p.ID).LastEnd = time.Time{}
	}
	return picked
}

func (f *authFixture) fail(t *testing.T, p config.Pair, err error, sum Summary) {
	t.Helper()
	f.app.mu.Lock()
	defer f.app.mu.Unlock()
	f.app.noteAuthResult(f.app.cfg.Get(), p, sum, err, f.app.st(p.ID))
}

func TestAuthFailureStopsAutomaticSyncForTheAccount(t *testing.T) {
	f := newAuthFixture(t)
	if got := f.picks(t); !got["first"] || !got["same"] || !got["own"] {
		t.Fatalf("before the failure every pair should be due: %v", got)
	}
	f.app.mu.Lock()
	f.app.retry["same"] = &retryState{at: time.Now()} // pending server retry
	f.app.changed["same"] = true                      // folder monitor saw a change
	f.app.mu.Unlock()

	f.fail(t, f.first, &dav.StatusError{Code: 401}, Summary{})

	got := f.picks(t)
	if got["first"] || got["same"] {
		t.Fatalf("automatic sync kept using a rejected login: %v", got)
	}
	if !got["own"] {
		t.Fatalf("a pair with other credentials was blocked too: %v", got)
	}
	f.app.mu.Lock()
	if f.app.retry["same"] != nil {
		t.Error("the pending server retry of a pair on the same account was kept")
	}
	if p, _ := f.app.dueRetry(f.app.cfg.Get(), time.Now()); p != nil {
		t.Errorf("a server retry is due for %s", p.ID)
	}
	f.app.mu.Unlock()
	for _, v := range f.app.PairViews() {
		blocked := v.ID != "own"
		if v.Status.AuthFailed != blocked || (blocked && v.Status.ErrorText != AuthBlockedText) {
			t.Errorf("%s: authFailed=%v text=%q", v.ID, v.Status.AuthFailed, v.Status.ErrorText)
		}
	}

	// The block survives a restart.
	f.app.Close()
	again, err := Open(f.dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	f.app = again
	defer again.Close()
	if got := f.picks(t); got["first"] || got["same"] || !got["own"] {
		t.Fatalf("after a restart: %v", got)
	}
}

func TestManualSyncSuccessClearsAuthBlock(t *testing.T) {
	f := newAuthFixture(t)
	defer f.app.Close()
	f.fail(t, f.first, &ftps.ReplyError{Op: "sign-in as", Code: 530}, Summary{})
	// A manual retry that fails again keeps the block.
	f.fail(t, f.first, &ftps.ReplyError{Op: "sign-in as", Code: 530}, Summary{})
	if got := f.picks(t); got["first"] || got["same"] {
		t.Fatalf("blocked pairs were picked: %v", got)
	}
	// A run that fails after signing in still proves the login works.
	f.fail(t, f.same, errors.New("local folder is missing"), Summary{remoteScanned: true})
	if got := f.picks(t); !got["first"] || !got["same"] {
		t.Fatalf("a successful login did not resume automatic sync: %v", got)
	}
}

func TestSavingTheConnectionClearsAuthBlock(t *testing.T) {
	f := newAuthFixture(t)
	defer f.app.Close()
	f.fail(t, f.same, &dav.StatusError{Code: 401}, Summary{})
	profile, _ := findConnection(f.app.cfg.Get(), config.ProtocolSFTP, "c1")
	f.app.connectionSavedAuth(profile)
	if got := f.picks(t); !got["first"] || !got["same"] {
		t.Fatalf("saving the connection did not clear the block: %v", got)
	}
}

func TestAuthFailureIsNotServerUnavailable(t *testing.T) {
	f := newAuthFixture(t)
	defer f.app.Close()
	// Remote-folder 4xx after an earlier sync normally counts as a server
	// still starting; a 401 must not, or the retry loop logs in forever.
	if err := f.app.db.Put(f.first.ID, "a", store.Rec{}); err != nil {
		t.Skip("cannot seed sync history:", err)
	}
	if f.app.serverUnavailable(f.first, &dav.StatusError{Method: "PROPFIND", Path: f.first.Remote, Code: 401}) {
		t.Fatal("a rejected login was scheduled for server retries")
	}
	if !f.app.serverUnavailable(f.first, &dav.StatusError{Method: "PROPFIND", Path: f.first.Remote, Code: 404}) {
		t.Fatal("control: a 404 on a synced remote folder should still retry")
	}
}

func TestSyncAllSkipsLoginBlockedPairs(t *testing.T) {
	f := newAuthFixture(t)
	defer f.app.Close()
	queued := func() map[string]bool {
		f.app.mu.Lock()
		defer f.app.mu.Unlock()
		got := map[string]bool{}
		for id := range f.app.trigger {
			got[id] = f.app.st(id).Queued
		}
		return got
	}

	// Sync all queued every pair, then the first run's login fails.
	f.app.SyncAll()
	f.app.mu.Lock()
	delete(f.app.trigger, f.first.ID) // the worker took "first" and ran it
	f.app.st(f.first.ID).Queued = false
	f.app.mu.Unlock()
	f.fail(t, f.first, &dav.StatusError{Code: 401}, Summary{})
	if got := queued(); got["same"] || !got["own"] || len(got) != 1 {
		t.Fatalf("queued runs after the block: %v, want only own", got)
	}
	f.app.mu.Lock()
	if f.app.st("same").Queued {
		t.Error("the dropped run still shows as queued")
	}
	delete(f.app.trigger, "own")
	f.app.mu.Unlock()

	f.app.SyncAll()
	if got := queued(); got["first"] || got["same"] || !got["own"] {
		t.Fatalf("Sync all queued a login-blocked pair: %v", got)
	}
	// The pair's own Sync now still tries once.
	if err := f.app.SyncNow(f.same.ID, false); err != nil {
		t.Fatal(err)
	}
	if got := queued(); !got["same"] {
		t.Fatalf("Sync now on a blocked pair was not queued: %v", got)
	}
}
