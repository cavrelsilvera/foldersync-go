package core

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/xml"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/webdav"

	"foldersync/internal/config"
	"foldersync/internal/dav"
	"foldersync/internal/fsx"
	"foldersync/internal/store"
)

type env struct {
	t     *testing.T
	local string
	nas   string // backing folder of the test WebDAV server
	srv   *httptest.Server
	c     *dav.Client
	db    *store.DB
	pair  config.Pair
	logs  []string
	tick  time.Duration
	// The stand-in NAS can copy two habits of the Apache server that Synology
	// builds on. Both are read on every request.
	weakStat    bool // a file asked about right after its upload gets a weak ETag
	props       bool // the NAS stores custom file properties
	ignoreStamp bool // the NAS claims to accept a date record but discards it
	failPuts    int  // this many uploads fail with a server error
}

func TestUploadOnceKeepsDeliveryHistoryWhenDestinationMoves(t *testing.T) {
	e := newEnv(t)
	e.pair.Direction = config.DirUpload
	e.write(e.locPath("incoming/first.zip"), "first delivery")
	if got := e.sync().Uploaded; got != 1 {
		t.Fatalf("initial copy uploaded %d files", got)
	}
	// Enable the new rule on an existing pair, with its current history.
	e.pair.OneWayMode = config.ModeUploadOnce
	e.write(e.nasPath("destination-only.zip"), "leave this alone")
	if err := os.Rename(e.nasPath("incoming"), e.nasPath("processed")); err != nil {
		t.Fatal(err)
	}
	if got := e.sync(); got.Uploaded+got.Downloaded+got.DeletedRemote+got.DeletedLocal != 0 || exists(e.nasPath("incoming")) {
		t.Fatalf("moving the delivered folder caused a sync change: %+v", got)
	}
	e.want(e.locPath("incoming/first.zip"), "first delivery")
	e.want(e.nasPath("processed/first.zip"), "first delivery")
	e.want(e.nasPath("destination-only.zip"), "leave this alone")
	e.write(e.locPath("incoming/first.zip"), "changed source version")
	e.write(e.locPath("new.zip"), "new file")
	if got := e.sync().Uploaded; got != 2 {
		t.Fatalf("new and edited files should each upload once, got %d", got)
	}
	e.want(e.nasPath("incoming/first.zip"), "changed source version")
	if err := os.Remove(e.nasPath("incoming/first.zip")); err != nil {
		t.Fatal(err)
	}
	if got := e.sync().Uploaded; got != 0 || exists(e.nasPath("incoming/first.zip")) {
		t.Fatalf("deleting the delivered file caused %d uploads", got)
	}
	e.want(e.locPath("incoming/first.zip"), "changed source version")
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, local: t.TempDir(), nas: t.TempDir()}
	h := &webdav.Handler{FileSystem: &propFS{Dir: webdav.Dir(e.nas), on: &e.props, props: map[string]map[xml.Name]webdav.Property{}}, LockSystem: webdav.NewMemLS()}
	e.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "user" || p != "pass" {
			w.WriteHeader(401)
			return
		}
		if e.failPuts > 0 && r.Method == "PUT" {
			e.failPuts--
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if e.ignoreStamp && r.Method == "PROPPATCH" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if e.weakStat && r.Method == "PROPFIND" && r.Header.Get("Depth") == "0" {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			for k, v := range rec.Header() {
				w.Header()[k] = v
			}
			w.Header().Del("Content-Length")
			w.WriteHeader(rec.Code)
			w.Write([]byte(strings.ReplaceAll(rec.Body.String(), "getetag>\"", "getetag>W/\"")))
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(e.srv.Close)
	pin := dav.Fingerprint(e.srv.Certificate())
	c, err := dav.New(e.srv.URL, "user", "pass", pin)
	if err != nil {
		t.Fatal(err)
	}
	e.c = c
	db, err := store.Open(filepath.Join(t.TempDir(), "state.db"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	e.db = db
	e.pair = config.Pair{ID: "p1", Local: e.local, Remote: "/data/sync", FollowLinks: true}
	if err := e.pair.Normalize(); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) nasPath(rel string) string {
	return filepath.Join(e.nas, "data", "sync", filepath.FromSlash(rel))
}
func (e *env) locPath(rel string) string { return filepath.Join(e.local, filepath.FromSlash(rel)) }

// write stamps each write with a distinct time so every edit is visible.
func (e *env) write(p, content string) {
	e.t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
	e.tick += 3 * time.Second
	mt := time.Now().Add(-time.Hour + e.tick).Truncate(time.Second)
	os.Chtimes(p, mt, mt)
}

func (e *env) read(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return "<missing>"
	}
	return string(b)
}

func (e *env) syncErr(force bool) (Summary, error) {
	e.logs = nil
	mode := manualSync
	if force {
		mode = manualSyncWithDeletes
	}
	return syncPair(context.Background(), e.pair, "PC1", e.c, e.db, mode, func(l, m string) { e.logs = append(e.logs, l+": "+m) })
}

func (e *env) sync() Summary {
	e.t.Helper()
	s, err := e.syncErr(false)
	if err != nil {
		e.t.Fatalf("sync failed: %v", err)
	}
	if s.Errors != 0 {
		e.t.Fatalf("sync reported errors: %v", e.logs)
	}
	return s
}

func (e *env) want(p, content string) {
	e.t.Helper()
	if got := e.read(p); got != content {
		e.t.Fatalf("%s = %q, want %q\nlogs: %v", p, got, content, e.logs)
	}
}

func glob(t *testing.T, pattern string) []string {
	m, _ := filepath.Glob(pattern)
	return m
}

func TestTwoWayLifecycle(t *testing.T) {
	e := newEnv(t)
	e.write(e.locPath("a.txt"), "local a")
	e.write(e.locPath("sub/deep/b #1 %.txt"), "local b")
	e.write(e.nasPath("r.txt"), "remote r")
	s := e.sync()
	if s.Uploaded != 2 || s.Downloaded != 1 {
		t.Fatalf("first sync: %+v", s)
	}
	e.want(e.nasPath("a.txt"), "local a")
	e.want(e.nasPath("sub/deep/b #1 %.txt"), "local b")
	e.want(e.locPath("r.txt"), "remote r")

	if s = e.sync(); s.Uploaded+s.Downloaded+s.DeletedLocal+s.DeletedRemote != 0 {
		t.Fatalf("second sync must do nothing: %+v %v", s, e.logs)
	}

	e.write(e.locPath("a.txt"), "local a v2")
	e.write(e.nasPath("r.txt"), "remote r v2")
	s = e.sync()
	if s.Uploaded != 1 || s.Downloaded != 1 || s.Conflicts != 0 {
		t.Fatalf("edit sync: %+v", s)
	}
	e.want(e.nasPath("a.txt"), "local a v2")
	e.want(e.locPath("r.txt"), "remote r v2")

	os.Remove(e.locPath("a.txt"))
	os.Remove(e.nasPath("r.txt"))
	s = e.sync()
	if s.DeletedLocal != 1 || s.DeletedRemote != 1 {
		t.Fatalf("delete sync: %+v", s)
	}
	e.want(e.nasPath("a.txt"), "<missing>")
	e.want(e.locPath("r.txt"), "<missing>")
	if len(glob(t, filepath.Join(e.local, trashDir, "*", "r.txt"))) != 1 {
		t.Fatal("local trash does not hold r.txt")
	}
	if len(glob(t, e.nasPath(trashDir+"/*/a.txt"))) != 1 {
		t.Fatal("NAS trash does not hold a.txt")
	}
	if s = e.sync(); s.Uploaded+s.Downloaded+s.DeletedLocal+s.DeletedRemote != 0 {
		t.Fatalf("sync after deletes must do nothing: %+v %v", s, e.logs)
	}
}

func TestEditBeatsDelete(t *testing.T) {
	e := newEnv(t)
	e.write(e.locPath("x.txt"), "one")
	e.write(e.locPath("y.txt"), "one")
	e.sync()
	os.Remove(e.locPath("x.txt"))
	e.write(e.nasPath("x.txt"), "edited on nas")
	os.Remove(e.nasPath("y.txt"))
	e.write(e.locPath("y.txt"), "edited locally")
	e.sync()
	e.want(e.locPath("x.txt"), "edited on nas")
	e.want(e.nasPath("y.txt"), "edited locally")
}

func TestFirstSyncIdenticalFilesMoveNothing(t *testing.T) {
	e := newEnv(t)
	e.write(e.locPath("same.txt"), "identical")
	e.write(e.nasPath("same.txt"), "identical")
	s := e.sync()
	if s.Uploaded+s.Downloaded+s.Conflicts != 0 {
		t.Fatalf("identical files must not transfer: %+v", s)
	}
}

func conflictSetup(t *testing.T, strategy string) *env {
	e := newEnv(t)
	e.pair.Conflict = strategy
	e.write(e.locPath("doc.txt"), "base")
	e.sync()
	e.write(e.locPath("doc.txt"), "local edit")
	e.write(e.nasPath("doc.txt"), "nas edit!!") // written later, so the NAS copy is newer
	return e
}

func TestConflictKeepBoth(t *testing.T) {
	e := conflictSetup(t, config.ConflictKeepBoth)
	s := e.sync()
	if s.Conflicts != 1 {
		t.Fatalf("%+v", s)
	}
	e.want(e.locPath("doc.txt"), "nas edit!!")
	e.want(e.nasPath("doc.txt"), "nas edit!!")
	lc := glob(t, e.locPath("doc (conflict PC1 *).txt"))
	rc := glob(t, e.nasPath("doc (conflict PC1 *).txt"))
	if len(lc) != 1 || len(rc) != 1 {
		t.Fatalf("conflict copies: local %v nas %v", lc, rc)
	}
	e.want(lc[0], "local edit")
	e.want(rc[0], "local edit")
	if s = e.sync(); s.Uploaded+s.Downloaded+s.Conflicts != 0 {
		t.Fatalf("must settle: %+v %v", s, e.logs)
	}
}

func TestConflictStrategies(t *testing.T) {
	for strategy, want := range map[string]string{
		config.ConflictNewest: "nas edit!!",
		config.ConflictRemote: "nas edit!!",
		config.ConflictLocal:  "local edit",
	} {
		e := conflictSetup(t, strategy)
		e.sync()
		e.want(e.locPath("doc.txt"), want)
		e.want(e.nasPath("doc.txt"), want)
		loser := "local edit"
		pattern := filepath.Join(e.local, trashDir, "*", "doc.txt")
		if want == "local edit" {
			loser, pattern = "nas edit!!", e.nasPath(trashDir+"/*/doc.txt")
		}
		m := glob(t, pattern)
		if len(m) != 1 {
			t.Fatalf("%s: the losing copy is not in trash", strategy)
		}
		e.want(m[0], loser)
	}
	e := conflictSetup(t, config.ConflictSkip)
	s := e.sync()
	e.want(e.locPath("doc.txt"), "local edit")
	e.want(e.nasPath("doc.txt"), "nas edit!!")
	if s.Conflicts != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestLinks(t *testing.T) {
	e := newEnv(t)
	e.props = true
	outside := t.TempDir()
	e.write(filepath.Join(outside, "in-link.txt"), "through link")
	e.write(filepath.Join(outside, "single.txt"), "linked file")
	if err := os.Symlink(outside, e.locPath("linked")); err != nil {
		t.Skip("symlinks not available:", err)
	}
	os.Symlink(filepath.Join(outside, "single.txt"), e.locPath("single-link.txt"))
	os.Symlink(e.local, e.locPath("loop"))      // points at its own parent
	os.Symlink(outside, e.locPath("zz-second")) // second route to the same folder
	os.Symlink(filepath.Join(outside, "gone"), e.locPath("broken"))
	s := e.sync()
	e.want(e.nasPath("linked/in-link.txt"), "through link")
	e.want(e.nasPath("single-link.txt"), "linked file")
	for _, p := range []string{"loop", "zz-second", "broken"} {
		if _, err := os.Stat(e.nasPath(p)); err == nil {
			t.Fatalf("%s must not reach the NAS", p)
		}
	}
	if s.Warnings != 3 {
		t.Fatalf("want 3 warnings (loop, duplicate, broken): %v", e.logs)
	}

	// A NAS edit lands in the link target, and the links stay links.
	e.write(e.nasPath("linked/in-link.txt"), "nas wrote this")
	e.write(e.nasPath("single-link.txt"), "nas wrote that")
	e.sync()
	e.want(filepath.Join(outside, "in-link.txt"), "nas wrote this")
	e.want(filepath.Join(outside, "single.txt"), "nas wrote that")
	for _, p := range []string{"linked", "single-link.txt"} {
		if fi, _ := os.Lstat(e.locPath(p)); fi == nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("%s is no longer a link", p)
		}
	}

	// A link whose target vanishes must not delete anything on the NAS.
	os.Rename(outside, outside+"-unplugged")
	e.sync()
	e.want(e.nasPath("linked/in-link.txt"), "nas wrote this")
}

func TestLinksNotFollowed(t *testing.T) {
	e := newEnv(t)
	e.pair.FollowLinks = false
	outside := t.TempDir()
	e.write(filepath.Join(outside, "f.txt"), "x")
	if err := os.Symlink(outside, e.locPath("linked")); err != nil {
		t.Skip(err)
	}
	e.write(e.locPath("plain.txt"), "p")
	e.sync()
	e.want(e.nasPath("plain.txt"), "p")
	if _, err := os.Stat(e.nasPath("linked")); err == nil {
		t.Fatal("link content reached the NAS")
	}
}

func TestHardlinkPreserved(t *testing.T) {
	for _, preserve := range []bool{true, false} {
		e := newEnv(t)
		e.pair.PreserveHardlinks = preserve
		other := filepath.Join(t.TempDir(), "other-name.txt")
		e.write(e.locPath("h.txt"), "v1")
		if err := os.Link(e.locPath("h.txt"), other); err != nil {
			t.Skip(err)
		}
		e.sync()
		e.write(e.nasPath("h.txt"), "v2 from nas")
		e.sync()
		e.want(e.locPath("h.txt"), "v2 from nas")
		fi, _ := os.Stat(e.locPath("h.txt"))
		if preserve {
			e.want(other, "v2 from nas")
			if fsx.Links(e.locPath("h.txt"), fi) != 2 {
				t.Fatal("hard link was broken")
			}
		} else {
			e.want(other, "v1")
		}
		if s := e.sync(); s.Uploaded+s.Downloaded != 0 {
			t.Fatalf("must settle: %+v", s)
		}
	}
}

func TestUploadOnly(t *testing.T) {
	e := newEnv(t)
	e.props = true
	e.pair.Direction = config.DirUpload
	e.write(e.locPath("a.txt"), "a")
	e.write(e.nasPath("extra.txt"), "only on nas")
	e.sync()
	e.want(e.nasPath("a.txt"), "a")
	e.want(e.locPath("extra.txt"), "<missing>") // nothing comes down
	e.want(e.nasPath("extra.txt"), "only on nas")

	e.write(e.nasPath("a.txt"), "changed on nas")
	s := e.sync()
	e.want(e.nasPath("a.txt"), "a") // source wins
	if s.Warnings != 1 || len(glob(t, e.nasPath(trashDir+"/*/a.txt"))) != 1 {
		t.Fatalf("overwrite must warn and trash the old copy: %+v %v", s, e.logs)
	}

	os.Remove(e.locPath("a.txt"))
	e.sync()
	e.want(e.nasPath("a.txt"), "a") // copy mode never deletes

	e.pair.OneWayMode = config.ModeMirror
	e.sync()
	e.want(e.nasPath("a.txt"), "<missing>")
	e.want(e.nasPath("extra.txt"), "<missing>")
}

func TestDownloadMirror(t *testing.T) {
	e := newEnv(t)
	e.pair.Direction = config.DirDownload
	e.pair.OneWayMode = config.ModeMirror
	e.write(e.nasPath("n.txt"), "n")
	e.write(e.nasPath("d/inner.txt"), "i")
	e.write(e.locPath("stray.txt"), "s")
	e.sync()
	e.want(e.locPath("n.txt"), "n")
	e.want(e.locPath("d/inner.txt"), "i")
	e.want(e.locPath("stray.txt"), "<missing>")
	e.want(e.nasPath("stray.txt"), "<missing>") // nothing goes up
	os.RemoveAll(e.nasPath("d"))
	e.sync()
	if _, err := os.Stat(e.locPath("d")); err == nil {
		t.Fatal("folder d must be gone locally")
	}
}

func TestFolders(t *testing.T) {
	e := newEnv(t)
	os.MkdirAll(e.locPath("empty-local"), 0o755)
	os.MkdirAll(e.nasPath("empty-nas/child"), 0o755)
	e.write(e.locPath("full/f.txt"), "f")
	e.sync()
	for _, p := range []string{e.nasPath("empty-local"), e.locPath("empty-nas/child"), e.nasPath("full")} {
		if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
			t.Fatalf("folder %s missing", p)
		}
	}
	os.RemoveAll(e.locPath("full"))
	os.RemoveAll(e.nasPath("empty-nas"))
	e.sync()
	for _, p := range []string{e.nasPath("full"), e.locPath("empty-nas")} {
		if _, err := os.Stat(p); err == nil {
			t.Fatalf("folder %s must be gone: %v", p, e.logs)
		}
	}
	if s := e.sync(); s.Uploaded+s.Downloaded != 0 {
		t.Fatalf("must settle: %+v", s)
	}
	if _, err := os.Stat(e.nasPath("empty-local")); err != nil {
		t.Fatal("untouched folder vanished")
	}
}

func TestMassDeleteGuard(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 12; i++ {
		e.write(e.locPath("f"+string(rune('a'+i))+".txt"), "x")
	}
	e.sync()
	ents, _ := os.ReadDir(e.local)
	for _, d := range ents {
		if !strings.HasPrefix(d.Name(), ".") {
			os.Remove(e.locPath(d.Name()))
		}
	}
	_, err := e.syncErr(false)
	if _, ok := err.(*MassDeleteError); !ok {
		t.Fatalf("want safety stop, got %v", err)
	}
	e.want(e.nasPath("fa.txt"), "x")
	if s, err := e.syncErr(true); err != nil || s.DeletedRemote != 12 {
		t.Fatalf("forced run: %+v %v", s, err)
	}
}

func TestMissingLocalRootDeletesNothing(t *testing.T) {
	e := newEnv(t)
	e.write(e.locPath("keep.txt"), "k")
	e.sync()
	os.Rename(e.local, e.local+"-gone")
	if _, err := e.syncErr(false); err == nil {
		t.Fatal("a missing local folder must stop the run")
	}
	e.want(e.nasPath("keep.txt"), "k")
}

func TestTLS(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	pin := dav.Fingerprint(e.srv.Certificate())
	if _, err := dav.New(strings.Replace(e.srv.URL, "https://", "http://", 1), "user", "pass", ""); err == nil {
		t.Fatal("plain http must be refused")
	}
	// Unknown certificate, no pin: refused, and the certificate comes back for approval.
	d := dav.Diagnose(ctx, e.srv.URL, "user", "pass", dav.TLSOptions{})
	if d.OK || !d.NeedsApproval || d.Cert == nil || d.Cert.Fingerprint != pin || !d.Cert.Has(dav.ProblemSelfSigned) {
		t.Fatalf("diagnose: %+v", d)
	}
	for _, s := range d.Steps {
		if s.Name == "WebDAV sign-in" {
			t.Fatal("the password must not travel before the certificate passes")
		}
	}
	c, _ := dav.New(e.srv.URL, "user", "pass", "")
	if _, err := c.List(ctx, "/"); err == nil || !strings.Contains(err.Error(), "does not trust the issuer") {
		t.Fatalf("an untrusted certificate must fail without a pin, in plain words: %v", err)
	}
	c, _ = dav.New(e.srv.URL, "user", "pass", strings.Repeat("ab", 32))
	if _, err := c.List(ctx, "/"); !errors.Is(err, dav.ErrPinMismatch) {
		t.Fatalf("a wrong pin must fail: %v", err)
	}
	if d := dav.Diagnose(ctx, e.srv.URL, "user", "pass", dav.TLSOptions{Pin: pin}); !d.OK {
		t.Fatalf("pinned: %+v", d)
	}
	d = dav.Diagnose(ctx, e.srv.URL, "user", "wrong", dav.TLSOptions{Pin: pin})
	if d.OK || d.NeedsApproval || !strings.Contains(d.Error, "WebDAV sign-in") || !strings.Contains(d.Error, "user name or password") {
		t.Fatalf("a wrong password must fail at the sign-in step: %+v", d)
	}
}

// certServer runs a TLS WebDAV server with a certificate built to order.
func certServer(t *testing.T, notBefore, notAfter time.Time, names []string, ips []net.IP) (url string, cert *x509.Certificate) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "synology"},
		NotBefore: notBefore, NotAfter: notAfter, DNSNames: names, IPAddresses: ips,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ = x509.ParseCertificate(der)
	h := &webdav.Handler{FileSystem: webdav.Dir(t.TempDir()), LockSystem: webdav.NewMemLS()}
	srv := httptest.NewUnstartedServer(h)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.URL, cert
}

func codes(ci *dav.CertInfo) string {
	var c []string
	for _, p := range ci.Problems {
		c = append(c, p.Code)
	}
	return strings.Join(c, ",")
}

func TestCertificateProblemsAreNamed(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	local := []net.IP{net.ParseIP("127.0.0.1")}
	cases := []struct {
		name                string
		notBefore, notAfter time.Time
		names               []string
		ips                 []net.IP
		want                string
		wantText            string
	}{
		{"expired", now.AddDate(-1, 0, 0), now.AddDate(0, 0, -20), nil, local, "expired,self-signed", "expired on"},
		{"not yet valid", now.AddDate(0, 0, 20), now.AddDate(1, 0, 0), nil, local, "not-yet-valid,self-signed", "starts on"},
		{"wrong host", now.Add(-time.Hour), now.AddDate(1, 0, 0), []string{"other-nas.example.com"}, nil, "hostname,self-signed", "issued for other-nas.example.com, not for 127.0.0.1"},
		{"self-signed only", now.Add(-time.Hour), now.AddDate(1, 0, 0), nil, local, "self-signed", "issued this certificate to itself"},
	}
	for _, tc := range cases {
		url, cert := certServer(t, tc.notBefore, tc.notAfter, tc.names, tc.ips)
		d := dav.Diagnose(ctx, url, "u", "p", dav.TLSOptions{})
		if d.OK || !d.NeedsApproval || d.Cert == nil || codes(d.Cert) != tc.want || !strings.Contains(d.Error, tc.wantText) {
			t.Fatalf("%s: problems %q, error %q", tc.name, codes(d.Cert), d.Error)
		}
		if !strings.HasPrefix(d.Error, "Certificate: ") || strings.Contains(d.Error, "dial") {
			t.Fatalf("%s: a certificate problem must be reported as one: %q", tc.name, d.Error)
		}
		if !d.Cert.NotAfter.Equal(cert.NotAfter) || d.Cert.Subject != "CN=synology" {
			t.Fatalf("%s: certificate details missing: %+v", tc.name, d.Cert)
		}
	}
}

func TestExpiredCertificateNeedsExplicitConsent(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	url, cert := certServer(t, now.AddDate(-1, 0, 0), now.AddDate(0, 0, -20), nil, []net.IP{net.ParseIP("127.0.0.1")})
	pin := dav.Fingerprint(cert)

	// A pin alone does not get past the expiry.
	d := dav.Diagnose(ctx, url, "u", "p", dav.TLSOptions{Pin: pin})
	if d.OK || !strings.Contains(d.Error, "expired on") {
		t.Fatalf("pin must not hide the expiry: %+v", d)
	}
	c, _ := dav.NewWith(url, "u", "p", dav.TLSOptions{Pin: pin})
	_, err := c.List(ctx, "/")
	var de *dav.CertDateError
	if !errors.As(err, &de) || !de.Expired {
		t.Fatalf("sync must stop on an expired pinned certificate: %v", err)
	}
	// Explicit consent works, and the engine learns the expiry date.
	var seen time.Time
	o := dav.TLSOptions{Pin: pin, AllowExpired: true, OnCert: func(c *x509.Certificate) { seen = c.NotAfter }}
	if d := dav.Diagnose(ctx, url, "u", "p", o); !d.OK {
		t.Fatalf("with consent: %+v", d)
	}
	c, _ = dav.NewWith(url, "u", "p", o)
	if _, err := c.List(ctx, "/"); err != nil || !seen.Equal(cert.NotAfter) {
		t.Fatalf("with consent: %v, seen %v", err, seen)
	}
}

func TestNetworkFailuresAreNamedByStage(t *testing.T) {
	ctx := context.Background()
	// Nothing listens: a TCP problem, and no certificate talk.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	d := dav.Diagnose(ctx, "https://"+addr, "u", "p", dav.TLSOptions{})
	if d.OK || d.NeedsApproval || !strings.HasPrefix(d.Error, "TCP connection: ") || !strings.Contains(d.Error, "refused the connection") {
		t.Fatalf("refused: %+v", d)
	}
	// A name that does not exist: a DNS problem.
	d = dav.Diagnose(ctx, "https://no-such-host.invalid:5006", "u", "p", dav.TLSOptions{})
	if d.OK || !strings.HasPrefix(d.Error, "DNS lookup: ") {
		t.Fatalf("dns: %+v", d)
	}
	// A plain HTTP port: a TLS handshake problem.
	plain := httptest.NewServer(http.NotFoundHandler())
	defer plain.Close()
	d = dav.Diagnose(ctx, strings.Replace(plain.URL, "http://", "https://", 1), "u", "p", dav.TLSOptions{})
	if d.OK || !strings.HasPrefix(d.Error, "TLS handshake: ") {
		t.Fatalf("plain http port: %+v", d)
	}
}

// chainServer serves a leaf signed by an intermediate, and sends both.
func chainServer(t *testing.T, interNotAfter time.Time) string {
	t.Helper()
	now := time.Now()
	mk := func(cn string, ca bool, notAfter time.Time, parent *x509.Certificate, parentKey *ecdsa.PrivateKey) (*x509.Certificate, []byte, *ecdsa.PrivateKey) {
		key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		tpl := &x509.Certificate{SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: cn},
			NotBefore: now.AddDate(-2, 0, 0), NotAfter: notAfter, BasicConstraintsValid: true, IsCA: ca,
			KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
			ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		if parent == nil {
			parent, parentKey = tpl, key
		}
		der, err := x509.CreateCertificate(rand.Reader, tpl, parent, &key.PublicKey, parentKey)
		if err != nil {
			t.Fatal(err)
		}
		c, _ := x509.ParseCertificate(der)
		return c, der, key
	}
	root, _, rootKey := mk("Test Root", true, now.AddDate(5, 0, 0), nil, nil)
	inter, interDER, interKey := mk("Test Intermediate R3", true, interNotAfter, root, rootKey)
	_, leafDER, leafKey := mk("dsm.example.com", false, now.AddDate(1, 0, 0), inter, interKey)
	h := &webdav.Handler{FileSystem: webdav.Dir(t.TempDir()), LockSystem: webdav.NewMemLS()}
	srv := httptest.NewUnstartedServer(h)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER, interDER}, PrivateKey: leafKey}}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestChainProblemsAreNamed(t *testing.T) {
	ctx := context.Background()
	// Leaf in date, intermediate expired: the report must name the intermediate.
	d := dav.Diagnose(ctx, chainServer(t, time.Now().AddDate(0, 0, -30)), "u", "p", dav.TLSOptions{})
	if d.OK || d.Cert == nil || codes(d.Cert) != "chain-expired" || !strings.Contains(d.Error, "Test Intermediate R3") || !strings.Contains(d.Error, "expired on") {
		t.Fatalf("expired intermediate: %q / %q", codes(d.Cert), d.Error)
	}
	if len(d.Cert.Chain) != 2 || d.Cert.Chain[0].Expired || !d.Cert.Chain[1].Expired || d.Cert.DateProblem() {
		t.Fatalf("chain details: %+v", d.Cert.Chain)
	}
	// Whole chain in date but from an unknown authority: untrusted, not expired.
	d = dav.Diagnose(ctx, chainServer(t, time.Now().AddDate(1, 0, 0)), "u", "p", dav.TLSOptions{})
	if d.OK || codes(d.Cert) != "untrusted" || !strings.Contains(d.Error, "Test Intermediate R3") {
		t.Fatalf("unknown authority: %q / %q", codes(d.Cert), d.Error)
	}
}

func TestApprovalIsRecorded(t *testing.T) {
	e := newEnv(t)
	app, err := Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	pw := "pass"
	in := ServerInput{URL: e.srv.URL, Username: "user", Password: &pw}
	d := app.TestServer(context.Background(), in)
	if d.Cert == nil || !d.NeedsApproval {
		t.Fatalf("%+v", d)
	}
	in.Pinned = d.Cert.Fingerprint
	if err := app.SetServer(in); err != nil {
		t.Fatal(err)
	}
	rec := app.Snapshot().Server.PinnedCert
	if rec == nil || rec.Subject != d.Cert.Subject || !rec.NotAfter.Equal(d.Cert.NotAfter) || rec.ApprovedAt.IsZero() || strings.Join(rec.Reasons, ",") != "self-signed" {
		t.Fatalf("approval record: %+v", rec)
	}
	logged := false
	for _, l := range app.Logs(0) {
		logged = logged || strings.Contains(l.Msg, "certificate approved") && strings.Contains(l.Msg, in.Pinned)
	}
	if !logged {
		t.Fatal("the approval must appear in the activity log")
	}
	// Saving again keeps the record; removing the pin removes it.
	first := rec.ApprovedAt
	app.SetServer(in)
	if r := app.Snapshot().Server.PinnedCert; r == nil || !r.ApprovedAt.Equal(first) {
		t.Fatal("re-saving must keep the approval record")
	}
	in.Pinned = ""
	app.SetServer(in)
	if app.Snapshot().Server.PinnedCert != nil {
		t.Fatal("removing the approval must remove the record")
	}
}
