package core

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/dav"
	"foldersync/internal/remote"
	"foldersync/internal/store"
)

const Version = "0.2.66"

// App is the sync engine shared by the desktop and browser interfaces.
type App struct {
	Dir string
	cfg *config.File
	db  *store.DB

	mu      sync.Mutex
	probed  map[string]bool // SFTP connections checked for upload resume this run
	dated   map[string]bool // connections that showed their date warning this run
	limits  connectionLimits
	joins   map[string]chan struct{} // running syncs that take local changes
	status  map[string]*PairStatus
	trigger map[string]bool // pair id -> allow deletes
	changed map[string]bool // automatic pairs with local changes to sync now
	wake    chan struct{}

	hold               map[string]int // pairs that must not run right now (being moved or re-pointed)
	runningMode        syncMode
	runningID          string             // the pair whose sync runs at this moment
	runCancel          context.CancelFunc // stops that run
	syncPaused         bool
	pauseInterrupted   bool
	offlineConnections map[string]bool        // accessed by the sync worker
	retry              map[string]*retryState // pairs waiting for the server to come back
	authBlocked        map[string]time.Time   // accounts whose login failed, by authKey

	pairEditMu sync.Mutex
	transfers  transferMonitor

	certMu       sync.Mutex
	tested       map[string]*dav.CertInfo // certificates seen by Test connection, by fingerprint
	certNotAfter time.Time                // expiry of the certificate the server last presented

	logMu   sync.Mutex
	logs    []LogEntry
	seq     int64
	logF    *os.File
	logDay  string // day of the lines in the current log file
	logNote string // why archiving failed, when it did

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

type PairStatus struct {
	Running   bool      `json:"running"`
	Automatic bool      `json:"automatic,omitempty"` // current or last sync
	LastStart time.Time `json:"lastStart"`
	LastEnd   time.Time `json:"lastEnd"`
	LastError string    `json:"lastError"`
	// ErrorText is LastError in plain words, with what the user can do.
	ErrorText    string  `json:"errorText,omitempty"`
	NeedsConfirm bool    `json:"needsConfirm"` // stopped by the delete safety check
	Summary      Summary `json:"summary"`
	Queued       bool    `json:"queued"`
	// RetryAt: the last run found the server unavailable; FolderSync checks
	// again at this time. RetryTried is when it last tried.
	RetryAt    time.Time `json:"retryAt"`
	RetryTried time.Time `json:"retryTried"`
	// AuthFailed: the login of this pair's account failed; automatic sync
	// waits until the connection is saved or a manual sync logs in.
	AuthFailed bool `json:"authFailed,omitempty"`
}

type LogEntry struct {
	Seq   int64     `json:"seq"`
	Time  time.Time `json:"time"`
	Pair  string    `json:"pair"`
	Level string    `json:"level"`
	Msg   string    `json:"msg"`
}

// ErrBusy means another engine already holds the data folder.
var ErrBusy = errors.New("another FolderSync engine is already running with this data folder")

// Open loads the settings and locks the state database.
func Open(dir string, wait time.Duration) (*App, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	cfg, err := config.Open(dir)
	if err != nil {
		return nil, err
	}
	db, err := store.Open(filepath.Join(dir, "state.db"), wait)
	if err != nil {
		if strings.Contains(err.Error(), "timeout") {
			return nil, ErrBusy
		}
		return nil, err
	}
	a := &App{Dir: dir, cfg: cfg, db: db, status: map[string]*PairStatus{}, trigger: map[string]bool{}, changed: map[string]bool{}, retry: map[string]*retryState{},
		authBlocked: loadAuthBlocks(dir),
		hold: map[string]int{}, wake: make(chan struct{}, 1)}
	a.logMu.Lock()
	a.openLog()
	a.logMu.Unlock()
	return a, nil
}

func (a *App) Config() config.Config { return a.cfg.Get() }

// Start waits for user-requested syncs and manages the activity log.
func (a *App) Start() {
	a.start(0)
}

// StartWithAutomaticSync also processes pairs that explicitly opt in.
func (a *App) StartWithAutomaticSync(interval time.Duration) {
	a.start(interval)
}

func (a *App) start(interval time.Duration) {
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.Log("", "info", "engine started, version "+Version)
	a.wg.Add(1)
	go a.loop(ctx, interval)
	a.wg.Add(1)
	go func() { // starts a new log file at midnight, also when nothing is logged
		defer a.wg.Done()
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				a.rollLog()
			}
		}
	}()
}

// Close stops running syncs and releases the data folder.
func (a *App) Close() {
	if a.cancel != nil {
		a.cancel()
	}
	a.wg.Wait()
	a.db.Close()
	if a.logF != nil {
		a.logF.Close()
	}
}

func (a *App) Log(pair, level, msg string) {
	a.logMu.Lock()
	defer a.logMu.Unlock()
	a.seq++
	e := LogEntry{Seq: a.seq, Time: now(), Pair: pair, Level: level, Msg: msg}
	if e.Time.Format(dayLayout) != a.logDay {
		a.openLog()
	}
	a.logs = append(a.logs, e)
	if len(a.logs) > 2000 {
		a.logs = append([]LogEntry(nil), a.logs[len(a.logs)-1500:]...)
	}
	if a.logF != nil {
		fmt.Fprintf(a.logF, "%s %-5s [%s] %s\n", e.Time.Format("2006-01-02 15:04:05"), level, pair, msg)
	}
}

// Logs returns entries newer than the given sequence number.
func (a *App) Logs(after int64) []LogEntry {
	a.logMu.Lock()
	defer a.logMu.Unlock()
	i := sort.Search(len(a.logs), func(i int) bool { return a.logs[i].Seq > after })
	return append([]LogEntry{}, a.logs[i:]...)
}

// LogCursor identifies the current activity log and its most recent entry.
func (a *App) LogCursor() (day string, sequence int64) {
	a.logMu.Lock()
	defer a.logMu.Unlock()
	return a.logDay, a.seq
}

func (a *App) st(id string) *PairStatus {
	s := a.status[id]
	if s == nil {
		s = &PairStatus{}
		a.status[id] = s
	}
	return s
}

func (a *App) loop(ctx context.Context, interval time.Duration) {
	defer a.wg.Done()
	// Retries of runs that found the server unavailable need the ticks even
	// without automatic sync.
	period := retryTick
	if interval > 0 {
		period = min(interval, retryTick)
	}
	timer := time.NewTicker(period)
	defer timer.Stop()
	ticks := timer.C
	for {
		for ctx.Err() == nil && a.runNext(ctx, interval) {
		}
		select {
		case <-ctx.Done():
			return
		case <-a.wake:
		case <-ticks:
		}
	}
}

// pickAutomatic runs the longest-waiting eligible pair first. Each pair waits
// its check interval from the completion of its previous run, unless its
// local folder changed since. Pairs without their own interval use interval.
func (a *App) pickAutomatic(pairs []config.Pair, now time.Time, interval time.Duration) *config.Pair {
	var pick *config.Pair
	var oldest time.Time
	cfg := a.cfg.Get()
	for i := range pairs {
		p := &pairs[i]
		if !p.AutoSync || p.Disabled || a.hold[p.ID] != 0 || a.retry[p.ID] != nil {
			continue // a pending retry decides when the pair runs again
		}
		if a.authBlockedLocked(cfg, *p) {
			continue // retrying a rejected login can lock the account
		}
		st := a.st(p.ID)
		due := !st.LastEnd.After(now.Add(-p.CheckInterval(interval))) || a.changed[p.ID]
		if !st.NeedsConfirm && due && (pick == nil || st.LastEnd.Before(oldest)) {
			pick, oldest = p, st.LastEnd
		}
	}
	return pick
}

func (a *App) runNext(ctx context.Context, interval time.Duration) bool {
	a.mu.Lock()
	if a.syncPaused {
		a.mu.Unlock()
		return false
	}
	cfg := a.cfg.Get()
	var pick *config.Pair
	mode := manualSync
	for i := range cfg.Pairs {
		p := &cfg.Pairs[i]
		if _, ok := a.trigger[p.ID]; ok && p.Disabled {
			delete(a.trigger, p.ID)
			a.st(p.ID).Queued = false
			continue
		}
		if allowDeletes, ok := a.trigger[p.ID]; ok && a.hold[p.ID] == 0 {
			pick = p
			if allowDeletes {
				mode = manualSyncWithDeletes
			}
			break
		}
	}
	started := time.Now()
	if pick == nil {
		if p, r := a.dueRetry(cfg, started); p != nil {
			if !r.ready {
				a.mu.Unlock()
				ok, err := a.probeServer(ctx, cfg, *p)
				a.mu.Lock()
				if IsAuthFailure(err) {
					s := a.st(p.ID)
					s.LastError, s.ErrorText = err.Error(), AuthBlockedText
					a.blockAuthLocked(cfg, *p)
				} else if a.retry[p.ID] == r && ctx.Err() == nil {
					if ok {
						r.ready = true
					} else {
						a.scheduleRetry(r, a.st(p.ID), time.Now())
					}
				}
				a.mu.Unlock()
				return ctx.Err() == nil
			}
			pick, mode = p, r.mode
		}
	}
	if pick == nil && interval > 0 {
		pick = a.pickAutomatic(cfg.Pairs, started, interval)
		mode = automaticSync
		if pick != nil && pick.AutoDeletes {
			mode = automaticSyncWithDeletes
		}
	}
	if pick == nil {
		a.mu.Unlock()
		return false
	}
	delete(a.trigger, pick.ID)
	delete(a.changed, pick.ID)
	s := a.st(pick.ID)
	s.Queued, s.Running, s.LastStart = false, true, started
	s.Automatic = mode.automatic()
	previous := s.Summary
	rctx, cancel := context.WithCancel(ctx)
	a.runningID, a.runningMode, a.runCancel = pick.ID, mode, cancel
	a.mu.Unlock()

	sum, err := a.runPair(rctx, cfg, *pick, mode)
	if mode == automaticSync && rctx.Err() == nil {
		a.logDeferredDeletions(pick.Name, previous, sum)
	}
	stopped := rctx.Err() != nil
	cancel()

	a.mu.Lock()
	defer a.mu.Unlock()
	a.runningID, a.runCancel = "", nil
	s.Running, s.LastEnd, s.Summary = false, time.Now(), sum
	s.LastError, s.ErrorText, s.NeedsConfirm = "", "", false
	if a.pauseInterrupted {
		a.pauseInterrupted = false
		if stopped && a.hold[pick.ID] == 0 {
			if mode.automatic() {
				s.LastEnd = time.Time{}
			} else if _, exists := a.findPair(pick.ID); exists {
				a.queue(pick.ID, false)
			}
		}
	}
	if err != nil && !stopped {
		s.LastError = err.Error()
		s.ErrorText = Describe(err, a.where(cfg, *pick)).Text()
		var md *MassDeleteError
		s.NeedsConfirm = errors.As(err, &md)
	}
	if !stopped {
		a.noteAuthResult(cfg, *pick, sum, err, s)
		a.noteRunForRetry(*pick, mode, err, s, s.LastEnd)
	}
	return true
}

func (a *App) logDeferredDeletions(pair string, previous, current Summary) {
	if current.DeletesDeferred && !previous.DeletesDeferred {
		a.Log(pair, "info", "deletions deferred until a manual sync")
	}
	if len(current.deferredFiles) == 0 {
		return
	}
	seen := make(map[deferredDeletion]bool, len(previous.deferredFiles))
	for _, entry := range previous.deferredFiles {
		seen[entry] = true
	}
	for _, entry := range current.deferredFiles {
		if !seen[entry] {
			side := "on this computer"
			if entry.fromNAS {
				side = "on the server"
			}
			a.Log(pair, "info", fmt.Sprintf("detected deletion %s: %s (waiting for a manual sync)", side, entry.path))
		}
	}
}

func (a *App) client(ctx context.Context, cfg config.Config, protocol, id string) (remote.Client, error) {
	profile, ok := findConnection(cfg, protocol, id)
	if !ok {
		return nil, errors.New("the selected connection is unavailable")
	}
	switch protocol {
	case config.ProtocolSFTP:
		c, err := a.sftpClient(ctx, profile)
		if err != nil {
			return nil, err
		}
		c.SetLimiters(a.limiters(profile))
		return c, nil
	case config.ProtocolFTP:
		c, err := a.ftpClient(ctx, profile)
		if err != nil {
			return nil, err
		}
		c.SetLimiters(a.limiters(profile))
		return c, nil
	case config.ProtocolNetwork:
		return networkClient(profile)
	}
	server := profile.WebDAV
	if server.URL == "" {
		return nil, errors.New("the server connection is not set up yet")
	}
	pass, err := a.connectionPassword(profile)
	if err != nil {
		return nil, err
	}
	if pass == "" {
		return nil, errors.New("no server password is stored for this account; enter it under Connections")
	}
	options := dav.TLSOptions{Pin: server.PinnedSHA256, AllowExpired: server.AllowExpired}
	if id == "" {
		options = a.tlsOptions(server.PinnedSHA256, server.AllowExpired)
	}
	if options.Proxy, err = webdavProxy(a.Dir, profile); err != nil {
		return nil, err
	}
	c, err := dav.NewWith(server.URL, server.Username, pass, options)
	if err != nil {
		return nil, err
	}
	c.SetLimiters(a.limiters(profile))
	return c, nil
}

func (a *App) tlsOptions(pin string, allowExpired bool) dav.TLSOptions {
	return dav.TLSOptions{Pin: pin, AllowExpired: allowExpired, OnCert: func(c *x509.Certificate) {
		a.certMu.Lock()
		a.certNotAfter = c.NotAfter
		a.certMu.Unlock()
		// A pin saved by an older version has no record yet; fill it in.
		if pin != "" && a.cfg.Get().Server.Pinned == nil {
			a.cfg.Update(func(cfg *config.Config) error {
				if cfg.Server.Pinned == nil && cfg.Server.PinnedSHA256 == dav.Fingerprint(c) {
					cfg.Server.Pinned = &config.PinnedCert{Subject: c.Subject.String(), Issuer: c.Issuer.String(),
						NotBefore: c.NotBefore, NotAfter: c.NotAfter}
				}
				return nil
			})
		}
	}}
}

// certWarning tells the user about a certificate that expired or soon will.
func (a *App) certWarning() string {
	a.certMu.Lock()
	t := a.certNotAfter
	a.certMu.Unlock()
	if t.IsZero() {
		return ""
	}
	days := int(time.Until(t).Hours() / 24)
	switch {
	case time.Now().After(t):
		return "The server certificate expired on " + t.Local().Format("2 Jan 2006") + ". Renew it on the server."
	case days <= 30:
		return fmt.Sprintf("The server certificate expires on %s (%d days left). Renew it on the server before then.", t.Local().Format("2 Jan 2006"), days)
	}
	return ""
}

func (a *App) runPair(ctx context.Context, cfg config.Config, pair config.Pair, mode syncMode) (Summary, error) {
	c, err := a.client(ctx, cfg, pair.Protocol(), pair.ConnectionID)
	if err != nil {
		if ctx.Err() == nil {
			a.noteConnectionResult(cfg, pair, Summary{}, err)
			a.logError(cfg, pair, err)
		}
		return Summary{}, err
	}
	defer c.Close()
	opts := a.runOptions(cfg, pair)
	if profile, ok := findConnection(cfg, pair.Protocol(), pair.ConnectionID); ok {
		opts.limitKBps = limitKBps(profile)
	}
	a.probeUploadResume(c, pair, &opts)
	a.warnDatesOnce(c, pair)
	join := make(chan struct{}, 1)
	opts.join = join
	a.mu.Lock()
	if a.joins == nil {
		a.joins = map[string]chan struct{}{}
	}
	a.joins[pair.ID] = join
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.joins, pair.ID)
		a.mu.Unlock()
	}()
	sum, err := syncPairWithOptions(ctx, pair, cfg.Machine, c, a.db, mode, func(level, msg string) { a.Log(pair.Name, level, msg) }, &a.transfers, opts)
	if ctx.Err() != nil {
		return sum, ctx.Err()
	}
	a.noteConnectionResult(cfg, pair, sum, err)
	if err != nil {
		a.logError(cfg, pair, err)
		return sum, err
	}
	runLabel := "sync"
	if mode.automatic() {
		runLabel = "automatic sync"
	}
	if !mode.automatic() || sum.Uploaded+sum.Downloaded+sum.DeletedLocal+sum.DeletedRemote+sum.Conflicts+sum.Warnings+sum.Errors+sum.Waiting+sum.Renamed > 0 {
		waiting := ""
		if sum.Waiting > 0 {
			waiting = fmt.Sprintf(", %d still being written", sum.Waiting)
		}
		if sum.SourcesMoved > 0 {
			waiting += fmt.Sprintf(", %d originals moved", sum.SourcesMoved)
		}
		if sum.Renamed > 0 {
			waiting += fmt.Sprintf(", %d renamed on the server", sum.Renamed)
		}
		a.Log(pair.Name, "info", fmt.Sprintf("%s finished: %d up, %d down, %d deleted, %d conflicts, %d errors%s%s",
			runLabel, sum.Uploaded, sum.Downloaded, sum.DeletedLocal+sum.DeletedRemote, sum.Conflicts, sum.Errors, waiting,
			sum.transferTotals()))
	}
	if sum.Errors > 0 {
		return sum, fmt.Errorf("%d files failed; see the activity log", sum.Errors)
	}
	return sum, nil
}

// Transfers returns active files followed by recent results, newest result first.
func (a *App) Transfers() []TransferView { return a.transfers.snapshot() }

// ---- methods for front ends ----

type ServerView struct {
	URL          string               `json:"url"`
	Username     string               `json:"username"`
	HasPassword  bool                 `json:"hasPassword"`
	Pinned       string               `json:"pinned"`
	AllowExpired bool                 `json:"allowExpired"`
	CertWarning  string               `json:"certWarning"`
	PinnedCert   *config.PinnedCert   `json:"pinnedCert"`
	Proxy        config.ProxySettings `json:"proxy"`
	HasProxyPass bool                 `json:"hasProxyPassword"`
	LimitKBps    int                  `json:"limitKBps"`
}

type PairView struct {
	config.Pair
	Status PairStatus `json:"status"`
}

type Snapshot struct {
	Version     string              `json:"version"`
	Machine     string              `json:"machine"`
	DataDir     string              `json:"dataDir"`
	Server      ServerView          `json:"server"`
	SFTP        SFTPView            `json:"sftp"`
	Pairs       []PairView          `json:"pairs"`
	Connections []ConnectionSummary `json:"connections"`
}

func (a *App) Snapshot() Snapshot {
	cfg := a.cfg.Get()
	server, _ := a.WebDAVSettings("")
	return Snapshot{Version: Version, Machine: cfg.Machine, DataDir: a.Dir, Server: server,
		SFTP: a.SFTPSettings(), Pairs: a.pairViews(cfg.Pairs), Connections: summarizeConnections(cfg)}
}

func (a *App) WebDAVSettings(id string) (ServerView, error) {
	profile, err := connectionInput(a.cfg.Get(), config.ProtocolWebDAV, id)
	if err != nil {
		return ServerView{}, err
	}
	pass, _ := a.connectionPassword(profile)
	warning := ""
	if id == "" {
		warning = a.certWarning()
	}
	s := profile.WebDAV
	proxyPass, _ := proxyPassword(a.Dir, profile)
	return ServerView{s.URL, s.Username, pass != "", s.PinnedSHA256, s.AllowExpired, warning, s.Pinned, s.Proxy, proxyPass != "", s.LimitKBps}, nil
}

// PairViews returns configured pairs and their current transfer status.
func (a *App) PairViews() []PairView {
	return a.pairViews(a.cfg.Get().Pairs)
}

func (a *App) pairViews(pairs []config.Pair) []PairView {
	a.mu.Lock()
	defer a.mu.Unlock()
	cfg := a.cfg.Get()
	views := make([]PairView, 0, len(pairs))
	for _, p := range pairs {
		views = append(views, PairView{p, a.authStatusLocked(cfg, p, *a.st(p.ID))})
	}
	return views
}

// ServerInput carries the connection form. A nil Password keeps the stored one.
type ServerInput struct {
	ConnectionID string  `json:"connectionId"`
	Name         string  `json:"name"`
	URL          string  `json:"url"`
	Username     string  `json:"username"`
	Password     *string `json:"password"`
	Pinned       string  `json:"pinned"`
	// AllowExpired: the user chose to use the pinned certificate although it
	// is outside its validity dates.
	AllowExpired bool                 `json:"allowExpired"`
	Proxy        config.ProxySettings `json:"proxy"`
	// A nil or empty ProxyPassword keeps the stored one.
	ProxyPassword *string `json:"proxyPassword"`
	// LimitKBps is the bandwidth limit in KiB/s; 0 = full bandwidth.
	LimitKBps int `json:"limitKBps"`
}

func (a *App) password(in ServerInput) (string, error) {
	if in.Password != nil && *in.Password != "" {
		return *in.Password, nil
	}
	profile, err := connectionInput(a.cfg.Get(), config.ProtocolWebDAV, in.ConnectionID)
	if err != nil {
		return "", err
	}
	u, err := dav.ParseURL(in.URL)
	if err != nil || strings.TrimRight(u.String(), "/") != profile.WebDAV.URL || in.Username != profile.WebDAV.Username {
		return "", nil
	}
	return a.connectionPassword(profile)
}

// TestServer tries the connection stage by stage without saving anything.
func (a *App) TestServer(ctx context.Context, in ServerInput) dav.Diagnosis {
	pass, err := a.password(in)
	if err != nil {
		return dav.Diagnosis{Error: err.Error(), Steps: []dav.Step{{Name: "Stored password", Detail: err.Error()}}}
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	proxy, err := a.inputProxy(in)
	if err != nil {
		return dav.Diagnosis{Error: err.Error(), Steps: []dav.Step{{Name: "Proxy", Detail: err.Error()}}}
	}
	d := dav.Diagnose(ctx, in.URL, in.Username, pass, dav.TLSOptions{Pin: in.Pinned, AllowExpired: in.AllowExpired, Proxy: proxy})
	if d.Cert != nil {
		a.certMu.Lock()
		if a.tested == nil {
			a.tested = map[string]*dav.CertInfo{}
		}
		a.tested[d.Cert.Fingerprint] = d.Cert
		a.certMu.Unlock()
	}
	a.Log("", map[bool]string{true: "info", false: "warn"}[d.OK], "connection test: "+map[bool]string{true: "all steps passed", false: d.Error}[d.OK])
	return d
}

// SetServer saves the WebDAV connection settings.
func (a *App) SetServer(in ServerInput) error {
	_, err := a.SaveWebDAV(in)
	return err
}

func (a *App) SaveWebDAV(in ServerInput) (string, error) {
	a.pairEditMu.Lock()
	defer a.pairEditMu.Unlock()
	prior, err := connectionInput(a.cfg.Get(), config.ProtocolWebDAV, in.ConnectionID)
	if err != nil {
		return "", err
	}
	u, err := dav.ParseURL(in.URL)
	if err != nil {
		return "", err
	}
	user := strings.TrimSpace(in.Username)
	if user == "" {
		return "", errors.New("the user name is required")
	}
	profile := prior
	if profile.ID != "" {
		profile.Name = in.Name
	}
	pin := strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(in.Pinned))
	profile.WebDAV = config.Server{URL: strings.TrimRight(u.String(), "/"), Username: user,
		PinnedSHA256: pin, AllowExpired: in.AllowExpired && pin != ""}
	password, err := a.password(in)
	if err != nil {
		return "", err
	}
	if password == "" && (profile.ID != "" || connectionAddress(prior) != "" && connectionTarget(prior) != connectionTarget(profile)) {
		return "", errors.New("enter a password for this WebDAV connection")
	}
	proxy, err := a.inputProxy(in)
	if err != nil {
		return "", err
	}
	if proxy != nil && proxy.User != "" && proxy.Pass == "" {
		return "", errors.New("enter the proxy password")
	}
	profile.WebDAV.Proxy, _ = cleanProxy(in.Proxy)
	if err := checkLimit(in.LimitKBps); err != nil {
		return "", err
	}
	profile.WebDAV.LimitKBps = in.LimitKBps

	approved := ""
	if pin != "" {
		record := prior.WebDAV.Pinned
		if pin != prior.WebDAV.PinnedSHA256 || record == nil {
			a.certMu.Lock()
			seen := a.tested[pin]
			a.certMu.Unlock()
			record = &config.PinnedCert{ApprovedAt: time.Now()}
			if seen != nil {
				record.Subject, record.Issuer, record.NotBefore, record.NotAfter = seen.Subject, seen.Issuer, seen.NotBefore, seen.NotAfter
				for _, p := range seen.Problems {
					record.Reasons = append(record.Reasons, p.Code)
				}
			}
			approved = fmt.Sprintf("certificate approved: %s, issued by %s, valid until %s, SHA-256 %s (reasons: %s)",
				record.Subject, record.Issuer, record.NotAfter.Local().Format("2 Jan 2006"), pin, strings.Join(record.Reasons, ", "))
		}
		profile.WebDAV.Pinned = record
	}
	if in.Password == nil || *in.Password == "" {
		password = "" // preserve the saved password file on settings-only edits
	}
	if profile.ID == NewConnectionID {
		profile.ID = config.NewID() // the proxy password needs the final id
	}
	if err := storeProxyPassword(a.Dir, profile, proxy); err != nil {
		return "", err
	}
	id, err := a.saveConnection(profile, prior, password)
	if err != nil {
		undoProxyPassword(a.Dir, prior, profile)
		return "", err
	}
	a.dropOldProxyPassword(prior, profile)
	if approved != "" {
		a.Log("", "warn", approved)
	}
	if id == "" {
		a.certMu.Lock()
		a.certNotAfter = time.Time{}
		a.certMu.Unlock()
	}
	return id, nil
}

// ErrPathChanged means an edit points a pair at another folder and the
// caller has not said what to do with the content.
var ErrPathChanged = errors.New("the folder location or transfer protocol changed; review the change before saving")

// SavePair creates or updates a folder pair. It refuses an edit that changes
// a folder location; SavePairWith takes the decision for that case.
func (a *App) SavePair(p config.Pair) (config.Pair, error) {
	return a.SavePairWith(context.Background(), p, "")
}

// freeze stops a pair from syncing until the returned
// function runs. A sync of that pair in flight is interrupted first, so no
// run writes sync state for folders the pair is leaving.
func (a *App) freeze(id string) (release func()) {
	a.mu.Lock()
	a.hold[id]++
	if a.runningID == id && a.runCancel != nil {
		a.runCancel()
	}
	delete(a.trigger, id)
	if st := a.status[id]; st != nil {
		st.Queued = false
	}
	a.mu.Unlock()
	for {
		a.mu.Lock()
		running := a.runningID == id
		a.mu.Unlock()
		if !running {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	return func() {
		a.mu.Lock()
		a.hold[id]--
		if st := a.status[id]; st != nil {
			st.NeedsConfirm = false
		}
		a.mu.Unlock()
	}
}

func (a *App) findPair(id string) (config.Pair, bool) {
	for _, p := range a.cfg.Get().Pairs {
		if p.ID == id {
			return p, true
		}
	}
	return config.Pair{}, false
}

func (a *App) storePair(p config.Pair) error {
	return a.cfg.Update(func(c *config.Config) error {
		for i := range c.Pairs {
			if c.Pairs[i].ID == p.ID {
				c.Pairs[i] = p
				return nil
			}
		}
		c.Pairs = append(c.Pairs, p)
		return nil
	})
}

// SavePairWith creates or updates a folder pair. onPathChange says what to do
// when the edit changes a folder location or connection.
func (a *App) SavePairWith(ctx context.Context, p config.Pair, onPathChange string) (config.Pair, error) {
	a.pairEditMu.Lock()
	defer a.pairEditMu.Unlock()
	if err := p.Normalize(); err != nil {
		return p, err
	}
	old, exists := a.findPair(p.ID)
	changedConnection := exists && (old.Protocol() != p.Protocol() || old.ConnectionID != p.ConnectionID)
	changed := exists && (old.Local != p.Local || old.Remote != p.Remote || changedConnection)
	profile, found := findConnection(a.cfg.Get(), p.Protocol(), p.ConnectionID)
	if !found || p.Protocol() != config.ProtocolWebDAV && connectionAddress(profile) == "" {
		return p, errors.New("set up the selected connection before saving this pair")
	}
	if err := checkNetworkOverlap(profile, p); err != nil {
		return p, err
	}
	if changedConnection && onPathChange == ChangeMove {
		return p, errors.New("switching connections requires comparing the pair from scratch")
	}
	keepDates := onPathChange == ChangeKeepWebDAVDates
	if keepDates && (!exists || !canKeepWebDAVDates(old, p)) {
		return p, errors.New("keeping WebDAV dates requires switching an existing pair from WebDAV to SFTP with the same local folder")
	}
	if changed && onPathChange != ChangeMove && onPathChange != ChangeRescan && !keepDates {
		return p, ErrPathChanged
	}
	if changed && onPathChange == ChangeMove {
		if err := a.movePair(ctx, old, p); err != nil {
			return p, err
		}
		return p, nil
	}
	if fi, err := os.Stat(p.Local); errors.Is(err, fs.ErrNotExist) {
		return p, &LocalMissingError{p.Local}
	} else if err != nil {
		return p, fmt.Errorf("cannot open the local folder %s: %w", p.Local, err)
	} else if !fi.IsDir() {
		return p, fmt.Errorf("the local folder %s is a file, not a folder", p.Local)
	}
	if changed {
		// Re-scan: both old locations stay as they are. The pair forgets its
		// sync state and compares the new pairing from scratch.
		release := a.freeze(p.ID)
		defer release()
		if keepDates {
			if err := a.keepWebDAVDates(ctx, old, p); err != nil {
				return p, err
			}
		}
		if err := a.db.DropPair(p.ID); err != nil {
			return p, fmt.Errorf("could not reset sync history: %w", err)
		}
		if err := a.storePair(p); err != nil {
			return p, err
		}
		a.Log(p.Name, "info", "folder pair now points at "+p.Local+" and remote folder "+p.Remote+" over "+p.Protocol()+"; both will be compared from scratch")
		a.connectionSavedAuth(profile)
		return p, nil
	}
	if err := a.storePair(p); err != nil {
		return p, err
	}
	a.mu.Lock()
	if exists && a.runningID == p.ID && a.runningMode.automatic() &&
		(!p.AutoSync || (a.runningMode == automaticSyncWithDeletes && !p.AutoDeletes)) {
		a.runCancel()
	}
	if p.Disabled {
		a.stopPairLocked(p.ID)
	}
	s := a.st(p.ID)
	s.NeedsConfirm = false
	a.mu.Unlock()
	a.Log(p.Name, "info", "folder pair saved")
	a.connectionSavedAuth(profile)
	return p, nil
}

// DeletePair removes a pair and its state. Files on both sides stay.
func (a *App) DeletePair(id string) error {
	a.pairEditMu.Lock()
	defer a.pairEditMu.Unlock()
	release := a.freeze(id)
	defer release()
	err := a.cfg.Update(func(c *config.Config) error {
		for i := range c.Pairs {
			if c.Pairs[i].ID == id {
				c.Pairs = append(c.Pairs[:i], c.Pairs[i+1:]...)
				return nil
			}
		}
		return errors.New("folder pair not found")
	})
	if err != nil {
		return err
	}
	a.mu.Lock()
	delete(a.status, id)
	delete(a.trigger, id)
	a.clearRetry(id)
	delete(a.changed, id)
	a.mu.Unlock()
	return a.db.DropPair(id)
}

// SyncNow queues a specific pair. Delete approval applies to one run.
func (a *App) SyncNow(id string, allowDeletes bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, ok := a.findPair(id)
	if !ok {
		return errors.New("folder pair not found")
	}
	if p.Disabled {
		return ErrPairDisabled
	}
	if a.hold[id] != 0 {
		return errors.New("this folder pair is being edited")
	}
	st := a.st(id)
	if st.Running {
		return errors.New("this folder pair is already syncing")
	}
	if allowDeletes && !st.NeedsConfirm {
		return errors.New("there are no deletes awaiting approval for this folder pair")
	}
	a.queue(id, allowDeletes)
	return nil
}

// SyncAll queues the included pairs without granting delete approval.
func (a *App) SyncAll() {
	a.mu.Lock()
	defer a.mu.Unlock()
	cfg := a.cfg.Get()
	for _, p := range cfg.Pairs {
		if p.Paused || p.Disabled || a.hold[p.ID] != 0 || a.authBlockedLocked(cfg, p) {
			continue // a blocked login is tried only by the pair's own Sync now
		}
		st := a.st(p.ID)
		if !st.Running && !st.NeedsConfirm {
			a.queue(p.ID, false)
		}
	}
}

// SyncLocalChanges asks for an automatic run of a pair whose local folder
// changed. It uses the automatic mode and its deletion rules, and does nothing
// for pairs without automatic sync.
func (a *App) SyncLocalChanges(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p, ok := a.findPair(id); ok && p.AutoSync && !p.Disabled {
		a.changed[id] = true
		a.wakeWorker()
	}
}

// queue adds a request while holding a.mu and wakes the worker.
func (a *App) queue(id string, allowDeletes bool) {
	if p, ok := a.findPair(id); ok && p.Disabled {
		return
	}
	a.trigger[id] = allowDeletes || a.trigger[id]
	a.st(id).Queued = true
	a.wakeWorker()
}

func (a *App) wakeWorker() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// SyncPaused reports whether the current session is holding all sync runs.
func (a *App) SyncPaused() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.syncPaused
}

// SetSyncPaused stops the active run and holds queued and automatic runs.
func (a *App) SetSyncPaused(paused bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.syncPaused == paused {
		return
	}
	a.syncPaused = paused
	if paused {
		if a.runCancel != nil {
			a.pauseInterrupted = true
			a.runCancel()
		}
		a.Log("", "info", "all syncing paused")
		for id := range a.retry {
			a.clearRetry(id)
		}
	} else {
		a.Log("", "info", "syncing resumed")
		a.wakeWorker()
	}
}

func (a *App) SetPaused(id string, paused bool) error {
	return a.cfg.Update(func(c *config.Config) error {
		for i := range c.Pairs {
			if c.Pairs[i].ID == id {
				c.Pairs[i].Paused = paused
				return nil
			}
		}
		return errors.New("folder pair not found")
	})
}

type Listing struct {
	Path   string   `json:"path"`
	Parent string   `json:"parent"`
	Dirs   []string `json:"dirs"`
}

// BrowseLocal lists the folders inside a local folder, for the folder picker.
func (a *App) BrowseLocal(p string) (Listing, error) {
	if p == "" {
		if runtime.GOOS == "windows" {
			l := Listing{Dirs: []string{}}
			for c := 'A'; c <= 'Z'; c++ {
				d := string(c) + `:\`
				if _, err := os.Stat(d); err == nil {
					l.Dirs = append(l.Dirs, d)
				}
			}
			return l, nil
		}
		if h, err := os.UserHomeDir(); err == nil {
			p = h
		} else {
			p = "/"
		}
	}
	p = filepath.Clean(p)
	ents, err := os.ReadDir(p)
	if err != nil {
		return Listing{}, err
	}
	l := Listing{Path: p, Parent: filepath.Dir(p), Dirs: []string{}}
	if l.Parent == p {
		l.Parent = ""
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), internalPrefix) {
			continue
		}
		if fi, err := os.Stat(filepath.Join(p, e.Name())); err == nil && fi.IsDir() {
			l.Dirs = append(l.Dirs, filepath.Join(p, e.Name()))
		}
	}
	return l, nil
}

// BrowseRemote lists the folders inside a remote folder.
func (a *App) BrowseRemote(ctx context.Context, p string) (Listing, error) {
	return a.BrowseRemoteUsing(ctx, p, config.ProtocolWebDAV)
}

func (a *App) BrowseRemoteUsing(ctx context.Context, p, protocol string) (Listing, error) {
	return a.BrowseRemoteConnection(ctx, p, protocol, "")
}

func (a *App) BrowseRemoteConnection(ctx context.Context, p, protocol, id string) (Listing, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c, err := a.client(ctx, a.cfg.Get(), protocol, id)
	if err != nil {
		return Listing{}, err
	}
	defer c.Close()
	p = path.Clean("/" + p)
	ents, err := c.List(ctx, p)
	if err != nil {
		var status *dav.StatusError
		if errors.As(err, &status) && status.Code == http.StatusOK {
			return Listing{}, fmt.Errorf("check the HTTPS WebDAV address in Connections: %w", err)
		}
		if p == "/" && (errors.Is(err, remote.ErrNotFound) || errors.As(err, &status) && status.Code == http.StatusForbidden) {
			return Listing{}, fmt.Errorf("this server account could not browse the root. Enter a known shared folder path or check the account's permissions: %w", err)
		}
		return Listing{}, err
	}
	l := Listing{Path: p, Parent: path.Dir(p), Dirs: []string{}}
	if p == "/" {
		l.Parent = ""
	}
	for _, e := range ents {
		if e.IsDir && !strings.HasPrefix(e.Name, internalPrefix) {
			l.Dirs = append(l.Dirs, e.Path)
		}
	}
	sort.Strings(l.Dirs)
	return l, nil
}
