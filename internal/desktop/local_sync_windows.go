package desktop

import (
	"time"

	"foldersync/internal/core"
)

const (
	// localQuietPeriod lets files that are still being copied in settle.
	localQuietPeriod = 3 * time.Second
	// syncEchoGrace covers notifications for FolderSync's own writes that
	// arrive just after a run ends.
	syncEchoGrace = 2 * time.Second
	// waitingRetries bounds the retries for files that were still being
	// written; after that the regular server check picks them up.
	waitingRetries = 3
)

// pairSyncState is what the trigger needs to know about a pair right now.
type pairSyncState struct {
	eligible           bool // automatic sync on, not paused, no delete review
	busy               bool // running or queued
	running            bool
	lastStart, lastEnd time.Time
	transferred        int // files moved or deleted by the last run
	waiting            int // files the last run left because they were still being written
}

// localChangeTrigger decides when local folder changes should start an
// automatic sync. It is fed the watcher's running event count and the time
// of its latest event on every status tick.
//
// Changes seen during a run, or just after it, may be FolderSync's own
// writes, so they never start a run directly. They lead to one follow-up run
// after the run ends, which catches a real change made meanwhile. A follow-up
// that transfers nothing does not get another, so the pair cannot loop.
type localChangeTrigger struct {
	seen         uint64
	pending      bool
	last         time.Time // quiet period counts from here
	nextFollowUp bool      // the pending run is a follow-up
	runEvents    bool      // changes seen during the current run or its grace period
	settled      time.Time // end of the last run already handled
	requested    time.Time // when the trigger last started a run
	followUp     bool      // that run was a follow-up
	retries      int       // consecutive retries for files still being written
	joinPending  bool      // changes during a run not yet handed to it
	joinLast     time.Time // the latest of those changes
}

func (t *localChangeTrigger) due(now time.Time, events uint64, lastEvent time.Time, s pairSyncState) bool {
	if events != t.seen {
		t.seen = events
		switch {
		case lastEvent.IsZero(): // a restarted watch that has seen nothing yet
		case s.busy || (!s.lastEnd.IsZero() && !lastEvent.Before(s.lastStart) &&
			lastEvent.Before(s.lastEnd.Add(syncEchoGrace))):
			t.runEvents = true
			if s.running {
				t.joinPending, t.joinLast = true, lastEvent
			}
		default:
			t.pending, t.last = true, lastEvent
		}
	}
	if !s.eligible {
		t.pending, t.runEvents, t.nextFollowUp, t.settled = false, false, false, s.lastEnd
		return false
	}
	if s.busy {
		return false
	}
	if !s.lastEnd.IsZero() && !s.lastEnd.Equal(t.settled) {
		if now.Before(s.lastEnd.Add(syncEchoGrace)) {
			return false // let the run's own notifications arrive first
		}
		t.settleRun(s)
	}
	if !t.pending {
		return false
	}
	if s.lastStart.After(t.last) {
		t.pending, t.nextFollowUp = false, false // a later run already covered it
		return false
	}
	if now.Sub(t.last) < localQuietPeriod {
		return false
	}
	t.pending, t.requested, t.followUp, t.nextFollowUp = false, now, t.nextFollowUp, false
	return true
}

// settleRun decides what a finished run leaves to do.
func (t *localChangeTrigger) settleRun(s pairSyncState) {
	t.settled = s.lastEnd
	wasFollowUp := t.followUp && !t.requested.IsZero() && !s.lastStart.Before(t.requested)
	t.requested, t.followUp = time.Time{}, false
	if t.runEvents && !(wasFollowUp && s.transferred == 0) && !t.pending {
		t.pending, t.last, t.nextFollowUp = true, s.lastEnd, true
	}
	t.runEvents = false
	if s.waiting == 0 {
		t.retries = 0
	} else if t.retries < waitingRetries {
		t.retries++
		if !t.pending {
			t.pending, t.last = true, s.lastEnd
		}
	}
}

func localSyncState(pair core.PairView, appPaused bool) pairSyncState {
	st := pair.Status
	sum := st.Summary
	return pairSyncState{
		eligible:    pair.AutoSync && !appPaused && !st.NeedsConfirm,
		busy:        st.Running || st.Queued,
		running:     st.Running,
		lastStart:   st.LastStart,
		lastEnd:     st.LastEnd,
		transferred: sum.Uploaded + sum.Downloaded + sum.DeletedLocal + sum.DeletedRemote,
		waiting:     sum.Waiting,
	}
}

// syncLocalChanges starts automatic runs for pairs whose watched folder
// changed and has since been quiet.
func (d *desktop) syncLocalChanges(paused bool) {
	if d.localSync == nil {
		d.localSync = make(map[string]*localChangeTrigger)
	}
	now := time.Now()
	for _, pair := range d.pairs {
		watch := d.monitor.watches[pair.ID]
		if watch == nil {
			delete(d.localSync, pair.ID)
			continue
		}
		trigger := d.localSync[pair.ID]
		if trigger == nil {
			trigger = &localChangeTrigger{settled: pair.Status.LastEnd}
			d.localSync[pair.ID] = trigger
		}
		var last time.Time
		if nanos := watch.lastEvent.Load(); nanos != 0 {
			last = time.Unix(0, nanos)
		}
		state := localSyncState(pair, paused)
		if trigger.due(now, watch.events.Load(), last, state) {
			watch.changed.Store(false)
			reason := "local changes detected; starting automatic sync"
			if trigger.followUp {
				reason = "checking for changes made during the last sync"
			}
			d.app.Log(pair.Name, "info", reason)
			d.app.SyncLocalChanges(pair.ID)
		}
		if trigger.joinDue(now, state) {
			d.app.JoinLocalChanges(pair.ID)
		}
	}
}

// joinDue reports changes made during a run that have been quiet long
// enough to hand to that run. The follow-up run still checks after it.
func (t *localChangeTrigger) joinDue(now time.Time, s pairSyncState) bool {
	if !t.joinPending || !s.eligible || !s.running || now.Sub(t.joinLast) < localQuietPeriod {
		return false
	}
	t.joinPending = false
	return true
}
