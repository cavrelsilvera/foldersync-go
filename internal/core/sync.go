package core

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/fsx"
	"foldersync/internal/remote"
	"foldersync/internal/sshfs"
	"foldersync/internal/store"
)

const tmpPrefix = internalPrefix + "tmp-"

// Summary counts what one sync run did.
type Summary struct {
	Uploaded        int  `json:"uploaded"`
	Downloaded      int  `json:"downloaded"`
	DeletedLocal    int  `json:"deletedLocal"`
	DeletedRemote   int  `json:"deletedRemote"`
	Renamed         int  `json:"renamed,omitempty"` // server copies renamed to follow a local rename
	Conflicts       int  `json:"conflicts"`
	Warnings        int  `json:"warnings"`
	Errors          int  `json:"errors"`
	Waiting         int  `json:"waiting,omitempty"`      // automatic uploads of files still being written
	SourcesMoved    int  `json:"sourcesMoved,omitempty"` // sources moved to trash or deleted after their transfer
	Files           int  `json:"files"`
	DeletesDeferred bool `json:"deletesDeferred,omitempty"`
	deferredFiles   []deferredDeletion
	remoteScanned   bool
	connectionLost  bool
	up, down        directionTotal // finished transfers, for the finished line
}

// MassDeleteError stops a run that would delete most of the tracked files.
type MassDeleteError struct {
	Deletes, Tracked int
	Permanent        bool // the pair deletes instead of moving to trash
}

func (e *MassDeleteError) Error() string {
	what := "move %d of %d files to trash"
	if e.Permanent {
		what = "permanently delete %d of %d files"
	}
	return fmt.Sprintf("safety stop: this run would "+what+" on one side. Nothing was changed. Check both folders, then use \"Sync and allow deletes\"", e.Deletes, e.Tracked)
}

type kind int

const (
	kNone kind = iota
	kForget
	kUpload
	kDownload
	kDelLocal
	kDelRemote
	kResolve // both sides differ from the last synced state, or no state exists
	kRename  // a delivered file was renamed locally; rename the server copy to match
)

func localChanged(l *litem, s *store.Rec) bool  { return l.Size != s.LSize || l.Mtime != s.LMtime }
func remoteChanged(r *ritem, s *store.Rec) bool { return r.Ver != remote.NormVersion(s.RVer) }

// decide picks the action for one file from the three views of it:
// local now, server now, and the state recorded at the last sync.
func decide(p config.Pair, l *litem, r *ritem, s *store.Rec) kind {
	if l == nil && r == nil {
		if s != nil {
			return kForget
		}
		return kNone
	}
	switch p.Direction {
	case config.DirUpload:
		switch {
		case l == nil:
			if p.OneWayMode == config.ModeMirror {
				return kDelRemote
			}
			if s != nil {
				return kForget
			}
			return kNone
		case p.OneWayMode == config.ModeUploadOnce && s != nil && !localChanged(l, s):
			return kNone
		case r == nil:
			return kUpload
		case s == nil || remoteChanged(r, s):
			return kResolve
		case localChanged(l, s):
			return kUpload
		}
		return kNone
	case config.DirDownload:
		switch {
		case r == nil:
			if p.OneWayMode == config.ModeMirror {
				return kDelLocal
			}
			if s != nil {
				return kForget
			}
			return kNone
		case l == nil:
			return kDownload
		case s == nil || localChanged(l, s):
			return kResolve
		case remoteChanged(r, s):
			return kDownload
		}
		return kNone
	}
	// two-way
	switch {
	case s == nil:
		if r == nil {
			return kUpload
		}
		if l == nil {
			return kDownload
		}
		return kResolve
	case l == nil:
		if remoteChanged(r, s) {
			return kDownload // an edit beats a delete
		}
		return kDelRemote
	case r == nil:
		if localChanged(l, s) {
			return kUpload // an edit beats a delete
		}
		return kDelLocal
	}
	lc, rc := localChanged(l, s), remoteChanged(r, s)
	switch {
	case lc && rc:
		return kResolve
	case lc:
		return kUpload
	case rc:
		return kDownload
	}
	return kNone
}

type syncMode uint8

const (
	manualSync syncMode = iota
	manualSyncWithDeletes
	automaticSync
	automaticSyncWithDeletes
)

func (m syncMode) automatic() bool {
	return m == automaticSync || m == automaticSyncWithDeletes
}

type deferredDeletion struct {
	path    string
	fromNAS bool
}

type fileAction struct {
	rel  string
	k    kind
	l    *litem
	r    *ritem
	s    *store.Rec
	from string // kRename: the old path, whose server copy r and record s describe
}

type run struct {
	ctx            context.Context
	pair           config.Pair
	filter         *config.Filter // the pair's Only include and Ignore lists
	mode           syncMode
	machine        string
	c              remote.Client
	transfers      *transferMonitor
	resume         remote.Resumable
	resumeOwner    string
	activePartials map[string]bool
	db             *store.DB
	logf           func(level, msg string)
	stamp          string
	sum            Summary
	made           map[string]bool // remote folders known to exist
	dateNotice     bool            // the run already reported a server date preservation problem
	mu             sync.Mutex      // shared upload counts and directory cache
	reconnector    remote.Reconnector
	space          remote.SpaceReporter
	reconnectMu    sync.Mutex
	reconnects     int
	lost           error                   // the session could not be restored
	noSpace        *OutOfSpaceError        // uploads stop for the rest of the run
	skipped        int                     // actions not started after a stop
	uploading      map[*atomic.Int64]int64 // bytes sent and size of running uploads
	fresh          map[string]string       // partials that replaced ones the server would not reopen
	opts           runOptions
	abandoned      []string            // server partials to delete at the end of the run
	join           joinState           // local files that joined the running sync
	done           chan struct{}       // closed when the run ends
	lanes          [2]*lane            // automatic large-file slots: downloads, uploads
	moved          [2]atomic.Int64     // bytes moved: downloads, uploads
	delivered      map[string]delivery // files transferred and recorded this run, for Move source
}

// touch tells the watcher that the run itself changes a local path, so the
// change does not start another run.
func (r *run) mkdirLocal(dir string) error {
	for d := dir; len(d) > len(r.pair.Local); d = filepath.Dir(d) {
		if filepath.Dir(d) == d {
			break
		}
	}
	return os.MkdirAll(dir, 0o755)
}

func (r *run) info(f string, a ...any) { r.logf("info", fmt.Sprintf(f, a...)) }
func (r *run) warn(f string, a ...any) {
	r.mu.Lock()
	r.sum.Warnings++
	r.mu.Unlock()
	r.logf("warn", fmt.Sprintf(f, a...))
}

func (r *run) abs(rel string) string   { return filepath.Join(r.pair.Local, filepath.FromSlash(rel)) }
func (r *run) rpath(rel string) string { return path.Join(r.pair.Remote, rel) }

func randName() string {
	b := make([]byte, 6)
	rand.Read(b)
	return tmpPrefix + hex.EncodeToString(b)
}

func isBlocked(blocked []string, rel string) bool {
	for _, b := range blocked {
		if rel == b || strings.HasPrefix(rel, b+"/") {
			return true
		}
	}
	return false
}

// syncPair runs one full sync of a folder pair.
func syncPair(ctx context.Context, pair config.Pair, machine string, c remote.Client, db *store.DB, mode syncMode, logf func(level, msg string)) (Summary, error) {
	return syncPairWithMonitor(ctx, pair, machine, c, db, mode, logf, nil)
}

func syncPairWithMonitor(ctx context.Context, pair config.Pair, machine string, c remote.Client, db *store.DB, mode syncMode, logf func(level, msg string), monitor *transferMonitor) (Summary, error) {
	return syncPairWithOptions(ctx, pair, machine, c, db, mode, logf, monitor, runOptions{})
}

func syncPairWithOptions(ctx context.Context, pair config.Pair, machine string, c remote.Client, db *store.DB, mode syncMode, logf func(level, msg string), monitor *transferMonitor, opts runOptions) (Summary, error) {
	var logMu sync.Mutex
	log := func(level, msg string) {
		logMu.Lock()
		defer logMu.Unlock()
		logf(level, msg)
	}
	r := &run{ctx: ctx, pair: pair, mode: mode, machine: machine, c: c, db: db, logf: log, transfers: monitor,
		stamp: time.Now().Format("20060102-150405"), made: map[string]bool{}, opts: opts, done: make(chan struct{})}
	defer func() {
		close(r.done)
		r.closeJoin()
		monitor.endRun(pair.ID)
	}()
	filter, err := config.PairFilter(pair)
	if err != nil {
		return Summary{}, err
	}
	r.filter = filter
	if pair.Protocol() == config.ProtocolSFTP || pair.Protocol() == config.ProtocolFTP {
		r.resume, _ = c.(remote.Resumable)
		if r.resume != nil {
			r.resumeOwner = r.partialOwner()
			r.activePartials = make(map[string]bool)
			r.reconnector, _ = c.(remote.Reconnector)
			r.space, _ = c.(remote.SpaceReporter)
			r.uploading = make(map[*atomic.Int64]int64)
			r.fresh = make(map[string]string)
		}
	}
	err = r.execute()
	return r.sum, err
}

func (r *run) execute() error {
	state, err := r.db.Load(r.pair.ID)
	if err != nil {
		return fmt.Errorf("cannot read the sync database: %w", err)
	}
	// Records the filters leave out stay as they are, so a file that comes
	// back into the sync later is not taken for one deleted meanwhile.
	for rel, rec := range state {
		if r.filter.OutOfScope(rel, rec.Dir) {
			delete(state, rel)
		}
	}
	root, err := r.c.Stat(r.ctx, r.pair.Remote)
	switch {
	case errors.Is(err, remote.ErrNotFound) && len(state) > 0:
		// A folder that vanished is not the same as a folder that was emptied.
		return fmt.Errorf("the remote folder %s no longer exists, but %d items were synced with it before. Nothing was changed. If the folder was moved or renamed on the server, edit this pair and point it at the new location", r.pair.Remote, len(state))
	case errors.Is(err, remote.ErrNotFound):
		if err := r.c.MkcolAll(r.ctx, r.pair.Remote); err != nil {
			return fmt.Errorf("cannot create remote folder %s: %w", r.pair.Remote, err)
		}
	case err != nil:
		return fmt.Errorf("cannot open remote folder %s: %w", r.pair.Remote, err)
	case !root.IsDir:
		return fmt.Errorf("%s on the server is a file, not a folder", r.pair.Remote)
	}
	r.made[path.Clean(r.pair.Remote)] = true
	ls, err := scanLocal(r.ctx, r.pair.Local, r.pair.FollowLinks, r.filter)
	if err != nil {
		return err
	}
	rs, err := scanRemote(r.ctx, r.c, r.pair.Remote, r.filter)
	if err != nil {
		return err
	}
	r.sum.remoteScanned = true
	r.noteSystemSkips(ls.systemSkipped, rs.systemSkipped)
	for _, w := range append(ls.warnings, rs.warnings...) {
		r.warn("%s", w)
	}
	for _, p := range rs.stale {
		r.c.Delete(r.ctx, p)
	}
	blocked := append(ls.blocked, rs.blocked...)

	set := map[string]struct{}{}
	for k := range ls.items {
		set[k] = struct{}{}
	}
	for k := range rs.items {
		set[k] = struct{}{}
	}
	for k := range state {
		set[k] = struct{}{}
	}
	paths := make([]string, 0, len(set))
	for k := range set {
		if !isBlocked(blocked, k) {
			paths = append(paths, k)
		}
	}
	sort.Strings(paths)

	files := r.localRenames(paths, ls.items, rs.items, state)
	renamed := map[string]bool{}
	for _, a := range files {
		renamed[a.rel], renamed[a.from] = true, true
	}
	var dirs []string
	delLocal, delRemote, tracked, localFiles, remoteFiles := 0, 0, 0, 0, 0
	for _, s := range state {
		if !s.Dir {
			tracked++
		}
	}
	for _, rel := range paths {
		var l *litem
		var ri *ritem
		var s *store.Rec
		if v, ok := ls.items[rel]; ok {
			l = &v
		}
		if v, ok := rs.items[rel]; ok {
			ri = &v
		}
		if v, ok := state[rel]; ok {
			s = &v
		}
		if renamed[rel] {
			if l != nil {
				r.sum.Files++
				localFiles++
			}
			if ri != nil {
				remoteFiles++
			}
			continue
		}
		if l != nil && ri != nil && l.IsDir != ri.IsDir {
			r.warn("skipped %s: it is a folder on one side and a file on the other", rel)
			continue
		}
		isDir := (l != nil && l.IsDir) || (ri != nil && ri.IsDir) || (l == nil && ri == nil && s != nil && s.Dir)
		if s != nil && s.Dir != isDir {
			s = nil
		}
		if isDir {
			dirs = append(dirs, rel)
			continue
		}
		if l != nil {
			r.sum.Files++
		}
		if l != nil {
			localFiles++
		}
		if ri != nil {
			remoteFiles++
		}
		k := decide(r.pair, l, ri, s)
		if r.mode == automaticSync && (k == kDelLocal || k == kDelRemote) {
			r.sum.DeletesDeferred = true
			r.sum.deferredFiles = append(r.sum.deferredFiles, deferredDeletion{rel, k == kDelLocal})
			continue
		}
		switch k {
		case kDelLocal:
			delLocal++
		case kDelRemote:
			delRemote++
		}
		if k != kNone {
			files = append(files, fileAction{rel: rel, k: k, l: l, r: ri, s: s})
		}
	}
	// Safety stop: a run that would trash most of one side needs a person's
	// yes. The files present on that side count too, so a pair with no sync
	// state yet (a new or re-scanned mirror) gets the same protection.
	if r.mode != manualSyncWithDeletes {
		for _, side := range [][2]int{{delLocal, localFiles}, {delRemote, remoteFiles}} {
			deletes, files := side[0], side[1]
			basis := max(tracked, files)
			if r.mode == automaticSyncWithDeletes {
				basis = files
			}
			if (basis >= 10 && deletes*2 > basis) || (r.mode == automaticSyncWithDeletes && deletes > 0 && deletes == files) {
				return &MassDeleteError{deletes, basis, r.pair.DeletePermanently}
			}
		}
	}

	var planned int64
	for _, a := range files {
		switch {
		case a.k == kUpload && a.l != nil:
			planned += a.l.Size
		case a.k == kDownload && a.r != nil:
			planned += a.r.Size
		}
	}
	r.transfers.beginRun(r.pair.ID, planned)
	r.openJoin(files, rs.items, state, blocked)

	if r.resume != nil && r.pair.UploadAuto() {
		files = r.autoBatch(files, true, func(a fileAction) bool { return a.k == kUpload }, true)
	} else if r.resume != nil && r.pair.UploadLimit() > 1 {
		files = r.transferBatch(files, r.pair.UploadLimit(), func(a fileAction) bool { return a.k == kUpload }, true)
	}
	independent := func(a fileAction) bool {
		return a.k == kDownload && r.independentDownload(a, ls.linkDirs)
	}
	if r.resume != nil && r.pair.DownloadAuto() {
		files = r.autoBatch(files, false, independent, false)
	} else if r.resume != nil && r.pair.DownloadLimit() > 1 {
		files = r.transferBatch(files, r.pair.DownloadLimit(), independent, false)
	}
	for _, a := range files {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		r.applyFile(a)
	}
	r.drainJoined()
	if err := r.stopNotice(); err != nil {
		return err
	}
	r.deleteAbandoned()
	r.expirePartials(ls.expiredPartials, rs.expiredPartials)
	r.syncDirs(dirs, ls.items, rs.items, state)
	r.emptyTrash()
	return r.ctx.Err()
}

func (r *run) ensureRemoteDir(dir string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	dir = path.Clean(dir)
	if r.made[dir] {
		return nil
	}
	if err := r.c.MkcolAll(r.ctx, dir); err != nil {
		return err
	}
	r.made[dir] = true
	return nil
}

func (r *run) independentDownload(a fileAction, linkedDirs []string) bool {
	if isBlocked(linkedDirs, a.rel) {
		return false
	}
	if a.l == nil || (!r.pair.FollowLinks && !r.pair.PreserveHardlinks) {
		return true
	}
	fi, err := os.Lstat(r.abs(a.rel))
	return err == nil && fi.Mode().IsRegular() && (!r.pair.PreserveHardlinks || fsx.Links(r.abs(a.rel), fi) <= 1)
}

// With joined set, the batch keeps limit workers: one that runs out of files
// takes uploads that join the run, and waits for more while another worker
// is still busy. So files that arrive one by one during a long upload still
// run side by side, up to the pair's limit.
func (r *run) transferBatch(files []fileAction, limit int, include func(fileAction) bool, joined bool) []fileAction {
	jobs := make(chan fileAction, len(files))
	rest := files[:0]
	for _, a := range files {
		if include(a) {
			jobs <- a
		} else {
			rest = append(rest, a)
		}
	}
	close(jobs)
	var workers sync.WaitGroup
	r.startWorkers(&workers, jobs, limit, joined, nil, nil)
	workers.Wait()
	return rest
}

// startWorkers runs count workers on jobs. With joined set they stay for
// uploads that join the run and that take accepts. A gate holds each file
// until its lane has a free slot.
func (r *run) startWorkers(workers *sync.WaitGroup, jobs chan fileAction, count int, joined bool, take func(fileAction) bool, gate *lane) {
	if !joined {
		count = min(count, len(jobs))
	}
	apply := func(a fileAction) {
		if gate != nil {
			if !gate.enter(r.ctx) {
				return
			}
			defer gate.leave()
		}
		r.applyFile(a)
	}
	for range count {
		r.workerBusy(1)
		workers.Go(func() {
			for a := range jobs {
				if r.ctx.Err() != nil {
					break
				}
				apply(a)
			}
			if !joined {
				r.workerBusy(-1)
				return
			}
			for {
				a, ok := r.awaitJoined(take)
				if !ok {
					return
				}
				apply(a)
			}
		})
	}
}

// errChangedDuringUpload means the source was still being written while it uploaded.
var errChangedDuringUpload = errors.New("the file changed during the upload; it will be sent again on the next run")

// errGoneDuringUpload means the source was renamed or deleted while it uploaded.
var errGoneDuringUpload = errors.New("the file was renamed or deleted during the upload")

// fileStillBeingWritten reports an upload that met a file another program
// still has open for writing, or that changed while it was sent.
func fileStillBeingWritten(err error) bool {
	return fsx.IsSharingViolation(err) || errors.Is(err, errChangedDuringUpload)
}

func (r *run) applyFile(a fileAction) {
	if r.skipAfterStop(a) {
		return
	}
	err := r.applyRetrying(a)
	// Only a plain upload or download that succeeded moves its source; a
	// conflict resolution never does.
	if d, ok := r.takeDelivered(a.rel); ok && err == nil && (a.k == kUpload || a.k == kDownload) {
		r.moveSource(a.rel, d)
	}
	var full *OutOfSpaceError
	if err != nil && r.ctx.Err() == nil && errors.As(err, &full) {
		r.noteOutOfSpace(full, a.rel)
		return
	}
	if err != nil && r.ctx.Err() == nil && a.k == kUpload && r.mode.automatic() && fileStillBeingWritten(err) {
		r.mu.Lock()
		r.sum.Waiting++
		r.mu.Unlock()
		r.info("waiting for %s to finish writing; it uploads once the file is closed", a.rel)
		return
	}
	if err != nil && r.ctx.Err() == nil && errors.Is(err, errGoneDuringUpload) {
		r.info("%s was renamed or deleted while it uploaded, so it was not published; the next run picks up the change", a.rel)
		return
	}
	if err != nil && r.ctx.Err() == nil {
		r.mu.Lock()
		r.sum.Errors++
		r.sum.connectionLost = r.sum.connectionLost || isConnectionFailure(err)
		r.mu.Unlock()
		r.logf("error", fmt.Sprintf("%s: %v", a.rel, err))
	}
}

func (r *run) applyOnce(a fileAction) (err error) {
	switch a.k {
	case kForget:
		err = r.db.Delete(r.pair.ID, a.rel)
	case kUpload:
		err = r.upload(a.rel, a.r)
	case kDownload:
		err = r.download(a.rel, a.l, *a.r)
	case kDelLocal:
		err = r.delLocal(a.rel, *a.l)
	case kDelRemote:
		err = r.delRemote(a.rel, *a.r)
	case kResolve:
		err = r.resolve(a.rel, *a.l, *a.r, a.s)
	case kRename:
		err = r.renameRemote(a)
	}
	return err
}

// checkRemote confirms the server copy still matches what the scan saw.
func (r *run) checkRemote(rel string, expect *ritem) error {
	cur, err := r.c.Stat(r.ctx, r.rpath(rel))
	switch {
	case errors.Is(err, remote.ErrNotFound):
		if expect == nil {
			return nil
		}
	case err != nil:
		return err
	case expect != nil && !cur.IsDir && !cur.Unsupported && cur.Version() == expect.Ver:
		return nil
	}
	return errors.New("the server copy changed during the sync; it will be handled on the next run")
}

// checkLocal confirms the local copy still matches what the scan saw.
func (r *run) checkLocal(rel string, expect *litem) (os.FileInfo, error) {
	fi, err := os.Stat(r.abs(rel))
	switch {
	case os.IsNotExist(err):
		if expect == nil {
			return nil, nil
		}
	case err != nil:
		return nil, err
	case expect != nil && !fi.IsDir() && fi.Size() == expect.Size && fi.ModTime().UnixNano() == expect.Mtime:
		return fi, nil
	}
	return nil, errors.New("the local copy changed during the sync; it will be handled on the next run")
}

// upload sends a local file to the server under a temp name, then renames it
// into place. expect is the server copy the scan saw (nil when there was none).
func (r *run) upload(rel string, expect *ritem) (result error) {
	abs := r.abs(rel)
	f, err := fsx.OpenSource(abs)
	if err != nil {
		return fmt.Errorf("could not open the local source file: %w", err)
	}
	defer f.Close()
	fi1, err := f.Stat()
	if err != nil {
		return err
	}
	if expect != nil && fi1.Size() == expect.Size {
		same, err := r.sameContent(rel)
		if err != nil {
			return err
		}
		if same {
			local := litem{Size: fi1.Size(), Mtime: fi1.ModTime().UnixNano()}
			if _, err := r.checkLocal(rel, &local); err != nil {
				return err
			}
			if err := r.checkRemote(rel, expect); err != nil {
				return err
			}
			r.info("checked %s: identical content kept both files in place", rel)
			return r.db.Put(r.pair.ID, rel, store.Rec{LSize: local.Size, LMtime: local.Mtime, RVer: expect.Ver})
		}
	}
	final := r.rpath(rel)
	progress, err := r.beginTransfer(rel, true, fi1.Size())
	if err != nil {
		return err
	}
	began := time.Now()
	defer func() { progress.finish(result, r.ctx.Err() != nil) }()
	if err := r.ensureRemoteDir(path.Dir(final)); err != nil {
		return fmt.Errorf("could not access the remote upload folder %q: %w", path.Dir(final), err)
	}
	tmp, err := r.uploadTemp(rel, path.Dir(final), f, fi1.Size(), fi1.ModTime(), progress)
	if err != nil {
		if r.resume == nil {
			r.c.Delete(context.WithoutCancel(r.ctx), tmp)
		}
		return err
	}
	fi2, err := os.Stat(abs)
	if os.IsNotExist(err) {
		r.c.Delete(r.ctx, tmp)
		return errGoneDuringUpload
	}
	if err != nil || !os.SameFile(fi1, fi2) || fi2.Size() != fi1.Size() || !fi2.ModTime().Equal(fi1.ModTime()) {
		r.c.Delete(r.ctx, tmp)
		return errChangedDuringUpload
	}
	if err := r.checkRemote(rel, expect); err != nil {
		if r.resume == nil {
			r.c.Delete(r.ctx, tmp)
		}
		return fmt.Errorf("could not check the remote destination %q before publishing: %w", final, err)
	}
	move := r.c.Move
	if r.resume != nil && expect == nil {
		move = r.c.MoveNew
	}
	if err := r.ctx.Err(); err != nil {
		return err
	}
	if err := move(r.ctx, tmp, final); err != nil && r.resume != nil && expect != nil && sshfs.Refused(err) && r.ctx.Err() == nil {
		if err := r.replaceRemote(tmp, final, err); err != nil {
			return err
		}
	} else if err != nil {
		if r.resume == nil {
			r.c.Delete(r.ctx, tmp)
		}
		return fmt.Errorf("could not publish the uploaded file as %q: %w", final, err)
	}
	st, err := r.c.Stat(r.ctx, final)
	if err != nil {
		return err
	}
	if stamper, ok := r.c.(remote.DateStamper); ok && r.resume == nil && !st.ModTime.Equal(fi1.ModTime()) {
		if err := r.saveUploadDate(stamper, final, fi1.ModTime(), st); err != nil && !r.dateNotice {
			r.dateNotice = true
			r.warn("could not confirm the original modified date for server uploads. A download may use the date reported by the server (%v)", err)
		}
		if err := r.ctx.Err(); err != nil {
			return err
		}
	} else if r.pair.Protocol() == config.ProtocolSFTP && !st.ModTime.Equal(fi1.ModTime().Truncate(time.Second)) {
		r.warn("%s: the SFTP server changed the modified date after publishing the file", rel)
	}
	r.transferDone(rel, true, fi1.Size(), progress, began)
	if err := r.db.Put(r.pair.ID, rel, store.Rec{LSize: fi1.Size(), LMtime: fi1.ModTime().UnixNano(), RVer: st.Version()}); err != nil {
		return err
	}
	dateSet := sameDate(st, fi1.ModTime())
	if !dateSet {
		if saved, err := r.c.Stat(r.ctx, final); err == nil && saved.Version() == st.Version() {
			dateSet = sameDate(saved, fi1.ModTime()) // the date record saved above
		}
	}
	r.noteDelivered(rel, delivery{upload: true, size: fi1.Size(), source: fi1, version: st.Version(), mtime: fi1.ModTime(), dateSet: dateSet})
	return nil
}

func (r *run) saveUploadDate(stamper remote.DateStamper, final string, mtime time.Time, uploaded remote.Entry) error {
	if err := stamper.SetStamp(r.ctx, final, stampFor(mtime.UnixNano(), uploaded)); err != nil {
		return err
	}
	saved, err := r.c.Stat(r.ctx, final)
	if err != nil {
		return err
	}
	if date, ok := stampMtime(saved); !ok || date != mtime.UnixNano() || saved.Version() != uploaded.Version() {
		return errors.New("the server did not return the original date for the uploaded file version")
	}
	return nil
}

var errMissingModifiedDate = errors.New("the server did not report a modified date; this download was skipped")

// download fetches a server file into a temp file, then renames it into place.
// expect is the local copy the scan saw (nil when there was none).
func (r *run) download(rel string, expect *litem, rit ritem) (result error) {
	final := r.abs(rel)
	if expect != nil && expect.Size == rit.Size {
		// The server reports another version, but a version tag can change while
		// the bytes stay the same. A local file with the same content is left
		// exactly as it is: no temp file, no rename, no new date on the file
		// or on its folder.
		if same, err := r.sameContent(rel); err != nil {
			return err
		} else if same {
			if _, err := r.checkLocal(rel, expect); err != nil {
				return err
			}
			r.info("checked %s: same content on both sides, local file left untouched", rel)
			return r.db.Put(r.pair.ID, rel, store.Rec{LSize: expect.Size, LMtime: expect.Mtime, RVer: rit.Ver})
		}
	}
	if rit.Mtime.IsZero() {
		return errMissingModifiedDate
	}
	progress, err := r.beginTransfer(rel, false, rit.Size)
	if err != nil {
		return err
	}
	began := time.Now()
	defer func() { progress.finish(result, r.ctx.Err() != nil) }()
	if err := r.mkdirLocal(filepath.Dir(final)); err != nil {
		return err
	}
	dest := final
	if lfi, err := os.Lstat(final); err == nil && lfi.Mode()&os.ModeSymlink != 0 {
		// A linked file: write to the file behind the link and keep the link.
		if t, err := filepath.EvalSymlinks(final); err == nil {
			dest = t
		}
	}
	tmp, err := r.downloadTemp(rel, dest, rit, progress)
	if err == nil {
		err = r.checkRemote(rel, &rit)
	}
	var cur os.FileInfo
	if err == nil {
		cur, err = r.checkLocal(rel, expect)
	}
	if err != nil {
		if r.resume == nil && tmp != "" {
			os.Remove(tmp)
		}
		return err
	}
	if err := r.ctx.Err(); err != nil {
		if r.resume == nil {
			os.Remove(tmp)
		}
		return err
	}
	if err := setModifiedDate(tmp, rit.Mtime); err != nil {
		if r.resume == nil {
			os.Remove(tmp)
		}
		return err
	}
	if cur != nil && r.pair.PreserveHardlinks && fsx.Links(dest, cur) > 1 {
		err = overwriteInPlace(tmp, dest, cur.ModTime(), rit.Mtime)
		if err == nil || r.resume == nil {
			os.Remove(tmp)
		}
	} else {
		if cur != nil {
			os.Chmod(tmp, cur.Mode().Perm())
		}
		err = replaceFile(r.ctx, tmp, dest)
		if err != nil {
			if r.resume == nil {
				os.Remove(tmp)
			}
			if cur != nil && (os.IsPermission(err) || fsx.IsSharingViolation(err)) {
				err = fmt.Errorf("cannot replace the local file: another program has it open or it is read-only. Close the program that uses it; the next run tries again (%w)", err)
			}
		}
	}
	if err != nil {
		return err
	}
	fi, err := os.Stat(final)
	if err != nil {
		return err
	}
	r.transferDone(rel, false, rit.Size, progress, began)
	if err := r.db.Put(r.pair.ID, rel, store.Rec{LSize: fi.Size(), LMtime: fi.ModTime().UnixNano(), RVer: rit.Ver}); err != nil {
		return err
	}
	r.noteDelivered(rel, delivery{size: rit.Size, version: rit.Ver, mtime: rit.Mtime})
	return nil
}

// replaceFile renames tmp over dest. A virus scanner, an indexer or a cloud
// client often holds a file for a moment, so a refused rename gets a few
// more tries before it counts as a failure.
func replaceFile(ctx context.Context, tmp, dest string) error {
	var err error
	for _, wait := range []time.Duration{0, 200 * time.Millisecond, 600 * time.Millisecond, 1500 * time.Millisecond} {
		if wait > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
		}
		if err = os.Rename(tmp, dest); err == nil || !(os.IsPermission(err) || fsx.IsSharingViolation(err)) {
			return err
		}
	}
	return err
}

func setModifiedDate(file string, date time.Time) error {
	if err := os.Chtimes(file, time.Time{}, date); err != nil {
		return fmt.Errorf("cannot preserve the modified date: %w", err)
	}
	return nil
}

// overwriteInPlace rewrites dest without replacing the file object, so every
// hard link to it sees the new content.
func overwriteInPlace(src, dest string, oldDate, newDate time.Time) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := setModifiedDate(dest, oldDate); err != nil {
		return err
	}
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	err = errors.Join(copyErr, out.Close())
	if err != nil {
		return errors.Join(err, setModifiedDate(dest, oldDate))
	}
	if err := setModifiedDate(dest, newDate); err != nil {
		return errors.Join(err, setModifiedDate(dest, oldDate))
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = setModifiedDate(dst, info.ModTime())
	}
	if err != nil {
		os.Remove(dst)
	}
	return err
}

// trashLocal moves a local file into the pair's trash folder.
func (r *run) trashLocal(rel string) error {
	src := r.abs(rel)
	dst := filepath.Join(r.pair.Local, trashDir, r.stamp, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err != nil {
		// A linked folder can sit on another drive, where a rename cannot reach.
		if cerr := copyFile(src, dst); cerr != nil {
			return fmt.Errorf("could not move the file to trash: %w", errors.Join(err, cerr))
		}
		return os.Remove(src)
	}
	return nil
}

// trashRemote moves a server file into the pair's trash folder on the server.
func (r *run) trashRemote(rel string) error {
	dst := path.Join(r.pair.Remote, trashDir, r.stamp, rel)
	if err := r.ensureRemoteDir(path.Dir(dst)); err != nil {
		return err
	}
	return r.c.Move(r.ctx, r.rpath(rel), dst)
}

// removeLocal deletes a local file, or moves it to trash unless the pair
// deletes permanently.
func (r *run) removeLocal(rel string) error {
	if r.pair.DeletePermanently {
		return os.Remove(r.abs(rel))
	}
	return r.trashLocal(rel)
}

// removeRemote deletes a server file, or moves it to trash on the server
// unless the pair deletes permanently.
func (r *run) removeRemote(rel string) error {
	if r.pair.DeletePermanently {
		return r.c.Delete(r.ctx, r.rpath(rel))
	}
	return r.trashRemote(rel)
}

// loserFate says what happened to a replaced copy.
func (r *run) loserFate() string {
	if r.pair.DeletePermanently {
		return "was deleted"
	}
	return "went to trash"
}

func (r *run) delLocal(rel string, l litem) error {
	if _, err := r.checkLocal(rel, &l); err != nil {
		return err
	}
	if err := r.removeLocal(rel); err != nil {
		return err
	}
	r.sum.DeletedLocal++
	if r.pair.DeletePermanently {
		r.info("deleted local %s (deleted on the server)", rel)
	} else {
		r.info("moved local %s to trash (deleted on the server)", rel)
	}
	return r.db.Delete(r.pair.ID, rel)
}

func (r *run) delRemote(rel string, ri ritem) error {
	if err := r.checkRemote(rel, &ri); err != nil {
		return err
	}
	if err := r.removeRemote(rel); err != nil {
		return err
	}
	r.sum.DeletedRemote++
	if r.pair.DeletePermanently {
		r.info("deleted server %s (deleted on this machine)", rel)
	} else {
		r.info("moved server %s to trash (deleted on this machine)", rel)
	}
	return r.db.Delete(r.pair.ID, rel)
}

// sameContent compares the local file with the server file byte by byte.
func (r *run) sameContent(rel string) (bool, error) {
	f, err := os.Open(r.abs(rel))
	if err != nil {
		return false, err
	}
	defer f.Close()
	body, _, err := r.c.Get(r.ctx, r.rpath(rel))
	if err != nil {
		return false, err
	}
	defer body.Close()
	return sameBytes(f, body)
}

func sameBytes(f, body io.Reader) (bool, error) {
	a, b := make([]byte, 256<<10), make([]byte, 256<<10)
	for {
		na, ea := io.ReadFull(f, a)
		nb, eb := io.ReadFull(body, b)
		endA := ea == io.EOF || ea == io.ErrUnexpectedEOF
		endB := eb == io.EOF || eb == io.ErrUnexpectedEOF
		if ea != nil && !endA {
			return false, ea
		}
		if eb != nil && !endB {
			return false, eb
		}
		if na != nb || !bytes.Equal(a[:na], b[:nb]) {
			return false, nil
		}
		if endA && endB {
			return true, nil
		}
		if endA != endB {
			return false, nil
		}
	}
}

func conflictName(rel, machine string, t time.Time) string {
	dir, base := path.Split(rel)
	ext := path.Ext(base)
	if ext == base { // dot file with no other extension
		ext = ""
	}
	clean := strings.Map(func(c rune) rune {
		if strings.ContainsRune(`\/:*?"<>|`, c) {
			return '-'
		}
		return c
	}, machine)
	return dir + strings.TrimSuffix(base, ext) + " (conflict " + clean + " " + t.Format("20060102-150405") + ")" + ext
}

// resolve handles a file that differs on both sides.
func (r *run) resolve(rel string, l litem, ri ritem, s *store.Rec) error {
	if l.Size == ri.Size {
		same, err := r.sameContent(rel)
		if err != nil {
			return err
		}
		if same {
			return r.db.Put(r.pair.ID, rel, store.Rec{LSize: l.Size, LMtime: l.Mtime, RVer: ri.Ver})
		}
	}
	switch r.pair.Direction {
	case config.DirUpload:
		r.warn("%s differed on the server; the local copy replaced it and the server copy %s", rel, r.loserFate())
		return r.localWins(rel, l, ri)
	case config.DirDownload:
		r.warn("%s differed on this machine; the server copy replaced it and the local copy %s", rel, r.loserFate())
		return r.remoteWins(rel, l, ri)
	}
	r.sum.Conflicts++
	strategy := r.pair.Conflict
	if strategy == config.ConflictNewest {
		if !time.Unix(0, l.Mtime).Before(ri.Mtime) {
			strategy = config.ConflictLocal
		} else {
			strategy = config.ConflictRemote
		}
	}
	switch strategy {
	case config.ConflictLocal:
		r.warn("conflict on %s: the local copy won; the server copy %s", rel, r.loserFate())
		return r.localWins(rel, l, ri)
	case config.ConflictRemote:
		r.warn("conflict on %s: the server copy won; the local copy %s", rel, r.loserFate())
		return r.remoteWins(rel, l, ri)
	case config.ConflictSkip:
		r.warn("conflict on %s: both sides changed; nothing was changed", rel)
		return nil
	}
	// keep both
	if ri.Mtime.IsZero() {
		return errMissingModifiedDate
	}
	if _, err := r.checkLocal(rel, &l); err != nil {
		return err
	}
	if err := r.checkRemote(rel, &ri); err != nil {
		return err
	}
	copyRel := conflictName(rel, r.machine, time.Now())
	if err := os.Rename(r.abs(rel), r.abs(copyRel)); err != nil {
		return err
	}
	r.warn("conflict on %s: kept both; the local copy is now %s", rel, path.Base(copyRel))
	if err := r.download(rel, nil, ri); err != nil {
		return err
	}
	err := r.upload(copyRel, nil)
	r.takeDelivered(copyRel) // a conflict copy never moves its source
	return err
}

func (r *run) localWins(rel string, l litem, ri ritem) error {
	if _, err := r.checkLocal(rel, &l); err != nil {
		return err
	}
	if err := r.checkRemote(rel, &ri); err != nil {
		return err
	}
	if r.pair.DeletePermanently {
		return r.upload(rel, &ri) // replaces the server copy in place
	}
	if err := r.trashRemote(rel); err != nil {
		return err
	}
	return r.upload(rel, nil)
}

func (r *run) remoteWins(rel string, l litem, ri ritem) error {
	if ri.Mtime.IsZero() {
		return errMissingModifiedDate
	}
	if _, err := r.checkLocal(rel, &l); err != nil {
		return err
	}
	if r.pair.DeletePermanently {
		return r.download(rel, &l, ri) // replaces the local copy in place
	}
	if err := r.trashLocal(rel); err != nil {
		return err
	}
	return r.download(rel, nil, ri)
}

// syncDirs creates folders that exist on one side only and removes folders
// that were deleted on the other side, once they are empty.
func (r *run) syncDirs(dirs []string, local map[string]litem, remote map[string]ritem, state map[string]store.Rec) {
	fail := func(rel string, err error) {
		if err != nil && r.ctx.Err() == nil {
			r.sum.Errors++
			r.logf("error", fmt.Sprintf("%s: %v", rel, err))
		}
	}
	record := func(rel string) error { return r.db.Put(r.pair.ID, rel, store.Rec{Dir: true}) }
	mkRemote := func(rel string) error {
		if err := r.ensureRemoteDir(r.rpath(rel)); err != nil {
			return err
		}
		return record(rel)
	}
	mkLocal := func(rel string) error {
		if err := r.mkdirLocal(r.abs(rel)); err != nil {
			return err
		}
		return record(rel)
	}
	twoWay := r.pair.Direction == config.DirTwoWay
	mirror := r.pair.OneWayMode == config.ModeMirror
	var rmLocal, rmRemote []string
	for _, rel := range dirs {
		if r.ctx.Err() != nil {
			return
		}
		_, l := local[rel]
		_, ri := remote[rel]
		s, hasState := state[rel]
		hasState = hasState && s.Dir
		switch {
		case l && ri:
			if !hasState {
				fail(rel, record(rel))
			}
		case !l && !ri:
			fail(rel, r.db.Delete(r.pair.ID, rel))
		case l:
			switch {
			case r.pair.Direction == config.DirUpload && r.pair.OneWayMode == config.ModeUploadOnce && hasState:
				// A folder moved after delivery can stay at its new location.
			case r.pair.Direction == config.DirUpload, twoWay && !hasState:
				fail(rel, mkRemote(rel))
			case twoWay, mirror:
				rmLocal = append(rmLocal, rel)
			}
		default:
			switch {
			case r.pair.Direction == config.DirDownload, twoWay && !hasState:
				fail(rel, mkLocal(rel))
			case twoWay, mirror:
				rmRemote = append(rmRemote, rel)
			}
		}
	}
	if r.mode == automaticSync {
		r.sum.DeletesDeferred = r.sum.DeletesDeferred || len(rmLocal)+len(rmRemote) > 0
		return
	}
	// Deepest first, so a folder is empty by the time its turn comes.
	sort.Sort(sort.Reverse(sort.StringSlice(rmLocal)))
	sort.Sort(sort.Reverse(sort.StringSlice(rmRemote)))
	for _, rel := range rmLocal {
		ents, err := os.ReadDir(r.abs(rel))
		if err != nil {
			fail(rel, err)
			continue
		}
		remaining := len(ents)
		for _, entry := range ents {
			if entry.Type().IsRegular() && r.abandonedPartial(entry.Name()) && os.Remove(filepath.Join(r.abs(rel), entry.Name())) == nil {
				remaining--
			}
		}
		if remaining == 0 {
			if err = os.Remove(r.abs(rel)); err == nil {
				err = r.db.Delete(r.pair.ID, rel)
			}
		} else if twoWay {
			err = mkRemote(rel) // still holds files, so it stays on both sides
		}
		fail(rel, err)
	}
	for _, rel := range rmRemote {
		ents, err := r.c.List(r.ctx, r.rpath(rel))
		if err != nil {
			fail(rel, err)
			continue
		}
		remaining := len(ents)
		for _, entry := range ents {
			if !entry.IsDir && !entry.Unsupported && r.abandonedPartial(entry.Name) && r.c.Delete(r.ctx, entry.Path) == nil {
				remaining--
			}
		}
		if remaining == 0 {
			if err = r.c.Delete(r.ctx, r.rpath(rel)); err == nil {
				delete(r.made, path.Clean(r.rpath(rel)))
				err = r.db.Delete(r.pair.ID, rel)
			}
		} else if twoWay {
			err = mkLocal(rel)
		}
		fail(rel, err)
	}
}
