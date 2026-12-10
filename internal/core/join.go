package core

import (
	"slices"
	"sync"
	"time"

	"foldersync/internal/store"
)

// A running sync takes in files that appear in the local folder while it
// runs, so they do not wait for the next run. The app signals the run when
// the folder monitor saw changes that have since been quiet; the run scans
// the local folder again and queues the new or changed files that only need
// an upload. Anything else (deletions, renames, conflicts) is left to the
// follow-up run the monitor starts after this one.

type joinState struct {
	handled map[string]bool // paths this run already acts on
	remote  map[string]ritem
	state   map[string]store.Rec
	blocked []string
	queue   []fileAction
	closed  bool // the run no longer takes files
	busy    int  // transfer workers that hold a file
	wake    *sync.Cond
}

// openJoin records what the run decided, then listens for local changes
// until the run ends.
func (r *run) openJoin(files []fileAction, remote map[string]ritem, state map[string]store.Rec, blocked []string) {
	r.mu.Lock()
	r.join = joinState{handled: map[string]bool{}, remote: remote, state: state, blocked: blocked, wake: sync.NewCond(&r.mu)}
	for _, a := range files {
		r.join.handled[a.rel] = true
	}
	r.mu.Unlock()
	if r.opts.join == nil {
		return
	}
	go func() {
		for {
			select {
			case <-r.ctx.Done():
				return
			case <-r.done:
				return
			case <-r.opts.join:
				r.takeLocalChanges()
			}
		}
	}()
}

// takeLocalChanges queues uploads for local files the run does not cover yet.
func (r *run) takeLocalChanges() {
	ls, err := scanLocal(r.ctx, r.pair.Local, r.pair.FollowLinks, r.filter)
	if err != nil {
		return // the follow-up run reports it
	}
	var added []fileAction
	r.mu.Lock()
	if r.join.closed {
		r.mu.Unlock()
		return
	}
	renames := r.renamePairs(ls.items, r.join.remote, r.join.state, func(rel string) bool {
		return isBlocked(r.join.blocked, rel) || isBlocked(ls.blocked, rel)
	})
	for rel, l := range ls.items {
		if l.IsDir || r.join.handled[rel] || isBlocked(r.join.blocked, rel) || isBlocked(ls.blocked, rel) {
			continue
		}
		var ri *ritem
		if v, ok := r.join.remote[rel]; ok {
			ri = &v
		}
		var s *store.Rec
		if v, ok := r.join.state[rel]; ok {
			s = &v
		}
		if ri != nil && ri.IsDir {
			continue
		}
		if decide(r.pair, &l, ri, s) != kUpload {
			continue
		}
		if _, ok := renames[rel]; ok {
			continue // the follow-up run renames the server copy instead
		}
		r.join.handled[rel] = true
		a := fileAction{rel: rel, k: kUpload, l: &l, r: ri, s: s}
		r.join.queue = append(r.join.queue, a)
		added = append(added, a)
	}
	if len(added) > 0 && r.join.wake != nil {
		r.join.wake.Broadcast()
	}
	r.mu.Unlock()
	for _, a := range added {
		r.transfers.enqueue(TransferView{PairID: r.pair.ID, Pair: r.pair.Name, File: a.rel, LocalRoot: r.pair.Local,
			RemoteRoot: r.pair.Remote, Upload: true, Size: a.l.Size})
		r.info("added %s to the running sync", a.rel)
	}
}

// workerBusy counts a transfer worker that holds a file, or is about to.
func (r *run) workerBusy(change int) {
	r.mu.Lock()
	r.join.busy += change
	if r.join.busy == 0 && r.join.wake != nil {
		r.join.wake.Broadcast()
	}
	r.mu.Unlock()
}

// awaitJoined gives a worker that finished its file the next upload that
// joined the run. While another worker is still busy it waits, because a
// file can join until that worker ends. It reports false when no file is
// queued and no worker is busy, or when the run stops.
func (r *run) awaitJoined(take func(fileAction) bool) (fileAction, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.join.busy--
	for {
		for i, a := range r.join.queue {
			if r.ctx.Err() == nil && (take == nil || take(a)) {
				r.join.queue = slices.Delete(r.join.queue, i, i+1)
				r.join.busy++
				return a, true
			}
		}
		if r.join.busy == 0 || r.join.wake == nil || r.ctx.Err() != nil {
			if r.join.wake != nil {
				r.join.wake.Broadcast()
			}
			return fileAction{}, false
		}
		r.join.wake.Wait()
	}
}

// drainJoined uploads what joined the run, until nothing is left, then
// stops taking files. Later changes go to the follow-up run.
func (r *run) drainJoined() {
	for r.ctx.Err() == nil {
		r.mu.Lock()
		batch := r.join.queue
		r.join.queue = nil
		if len(batch) == 0 {
			r.join.closed = true
		}
		r.mu.Unlock()
		if len(batch) == 0 {
			break
		}
		if r.resume != nil && r.pair.UploadAuto() {
			r.autoBatch(batch, true, func(fileAction) bool { return true }, true)
			continue
		}
		if r.resume != nil && r.pair.UploadLimit() > 1 {
			r.transferBatch(batch, r.pair.UploadLimit(), func(fileAction) bool { return true }, true)
			continue
		}
		for _, a := range batch {
			if r.ctx.Err() != nil {
				break
			}
			r.applyFile(a)
		}
	}
	r.closeJoin()
}

// closeJoin stops taking files and drops queued rows that did not start.
func (r *run) closeJoin() {
	r.mu.Lock()
	r.join.closed = true
	r.join.queue = nil
	r.mu.Unlock()
	r.transfers.dropQueued(r.pair.ID)
}

// enqueue shows a file that waits for a transfer slot.
func (m *transferMonitor) enqueue(view TransferView) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.queued == nil {
		m.queued = map[string]TransferView{}
	}
	m.next++
	view.ID, view.Started, view.Queued = m.next, time.Now(), true
	m.queued[queueKey(view)] = view
	if t := m.runs[view.PairID]; t != nil {
		t.planned += view.Size
	}
}

func (m *transferMonitor) dropQueued(pairID string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, v := range m.queued {
		if v.PairID == pairID {
			delete(m.queued, k)
		}
	}
}

func queueKey(v TransferView) string {
	direction := "down"
	if v.Upload {
		direction = "up"
	}
	return v.PairID + "\x00" + direction + "\x00" + v.File
}

// runTotals counts the bytes one pair's run moves, for its progress.
type runTotals struct {
	planned, done int64
}

func (m *transferMonitor) beginRun(pairID string, planned int64) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.runs == nil {
		m.runs = map[string]*runTotals{}
	}
	m.runs[pairID] = &runTotals{planned: planned}
}

func (m *transferMonitor) endRun(pairID string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.runs, pairID)
}

// RunProgress reports the bytes a pair's running sync has moved and the
// bytes it plans to move. ok is false when no run is transferring files.
func (a *App) RunProgress(pairID string) (done, total int64, ok bool) {
	m := &a.transfers
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.runs[pairID]
	if t == nil || t.planned <= 0 {
		return 0, 0, false
	}
	done = t.done
	for _, p := range m.active {
		if p.view.PairID == pairID {
			done += min(p.bytes.Load(), p.view.Size)
		}
	}
	return min(done, t.planned), t.planned, true
}

// JoinLocalChanges hands settled local changes to the pair's running sync.
// It reports false when that pair is not syncing.
func (a *App) JoinLocalChanges(id string) bool {
	a.mu.Lock()
	join := a.joins[id]
	a.mu.Unlock()
	if join == nil {
		return false
	}
	select {
	case join <- struct{}{}:
	default: // a scan is already pending
	}
	return true
}
