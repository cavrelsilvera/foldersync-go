package desktop

import (
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

var syncTestStart = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

// pairClock simulates one pair's runs for the trigger tests.
type pairClock struct {
	t       *testing.T
	trigger localChangeTrigger
	events  uint64
	last    time.Time
	state   pairSyncState
}

func newPairClock(t *testing.T) *pairClock {
	return &pairClock{t: t, state: pairSyncState{eligible: true,
		lastStart: syncTestStart.Add(-time.Hour), lastEnd: syncTestStart.Add(-time.Hour)}}
}

func (c *pairClock) change(at time.Time) { c.events, c.last = c.events+1, at }

func (c *pairClock) due(at time.Time) bool { return c.trigger.due(at, c.events, c.last, c.state) }

// run simulates a run from start to end that transfers files and makes
// notifications of its own when it transfers anything.
func (c *pairClock) run(start, end time.Time, transferred int) {
	c.state.busy, c.state.lastStart = true, start
	if c.due(start) {
		c.t.Fatal("a run was requested while one was running")
	}
	if transferred > 0 {
		c.change(start.Add((end.Sub(start)) / 2))
		if c.due(end) {
			c.t.Fatal("a run was requested while one was running")
		}
	}
	c.state.busy, c.state.lastEnd, c.state.transferred = false, end, transferred
}

func TestLocalChangeBurstStartsOneSyncAfterQuietPeriod(t *testing.T) {
	c := newPairClock(t)
	// A copy produces several notifications over two seconds.
	for i := range 5 {
		at := syncTestStart.Add(time.Duration(i) * 500 * time.Millisecond)
		c.change(at)
		if c.due(at) {
			t.Fatalf("sync started while files were still arriving (event %d)", i+1)
		}
	}
	last := syncTestStart.Add(2 * time.Second)
	if c.due(last.Add(localQuietPeriod - time.Millisecond)) {
		t.Fatal("sync started before the folder was quiet")
	}
	if !c.due(last.Add(localQuietPeriod)) {
		t.Fatal("no sync after the folder settled")
	}
	if c.due(last.Add(10 * time.Second)) {
		t.Fatal("one burst started a second sync")
	}
}

func TestRunWithDownloadsGetsExactlyOneFollowUp(t *testing.T) {
	c := newPairClock(t)
	start := syncTestStart
	c.run(start, start.Add(5*time.Second), 2) // downloads land locally
	end := c.state.lastEnd
	if c.due(end.Add(syncEchoGrace - time.Millisecond)) {
		t.Fatal("follow-up started inside the grace period")
	}
	if c.due(end.Add(syncEchoGrace)) {
		t.Fatal("follow-up started before the quiet period")
	}
	if !c.due(end.Add(localQuietPeriod)) {
		t.Fatal("no follow-up after a run that changed the folder")
	}
	if !c.trigger.followUp {
		t.Fatal("the follow-up was not marked as one")
	}
	// The follow-up finds nothing to transfer.
	followStart := end.Add(localQuietPeriod + 100*time.Millisecond)
	c.run(followStart, followStart.Add(time.Second), 0)
	for _, at := range []time.Time{followStart.Add(5 * time.Second), followStart.Add(time.Minute)} {
		if c.due(at) {
			t.Fatal("a quiet follow-up scheduled another run")
		}
	}
}

func TestQuietFollowUpWithNotificationsDoesNotLoop(t *testing.T) {
	c := newPairClock(t)
	c.run(syncTestStart, syncTestStart.Add(2*time.Second), 1)
	end := c.state.lastEnd
	c.due(end.Add(syncEchoGrace))
	if !c.due(end.Add(localQuietPeriod)) {
		t.Fatal("no follow-up")
	}
	// Even if the follow-up touches the folder, transferring nothing ends it.
	followStart := end.Add(4 * time.Second)
	c.state.busy, c.state.lastStart = true, followStart
	c.change(followStart.Add(100 * time.Millisecond))
	c.due(followStart.Add(200 * time.Millisecond))
	c.state.busy, c.state.lastEnd, c.state.transferred = false, followStart.Add(time.Second), 0
	if c.due(followStart.Add(time.Minute)) {
		t.Fatal("a follow-up that transferred nothing scheduled another")
	}
}

func TestUserChangeDuringRunIsSyncedByTheFollowUp(t *testing.T) {
	c := newPairClock(t)
	start := syncTestStart
	c.state.busy, c.state.lastStart = true, start
	c.change(start.Add(time.Second)) // the user saves a file mid-run
	if c.due(start.Add(time.Second)) {
		t.Fatal("sync requested during a run")
	}
	c.state.busy, c.state.lastEnd, c.state.transferred = false, start.Add(3*time.Second), 0
	c.due(c.state.lastEnd.Add(syncEchoGrace))
	if !c.due(c.state.lastEnd.Add(localQuietPeriod)) {
		t.Fatal("a change made during a run was left for the timer")
	}
}

func TestFileStillBeingWrittenIsRetriedABoundedNumberOfTimes(t *testing.T) {
	c := newPairClock(t)
	at := syncTestStart
	retries := 0
	for range 6 {
		c.state.lastStart, c.state.lastEnd, c.state.waiting = at, at.Add(time.Second), 1
		at = c.state.lastEnd.Add(localQuietPeriod)
		c.due(c.state.lastEnd.Add(syncEchoGrace))
		if c.due(at) {
			retries++
		}
		at = at.Add(time.Second)
	}
	if retries != waitingRetries {
		t.Fatalf("%d retries for a file still being written, want %d", retries, waitingRetries)
	}
	// Once the file uploads, the count starts over.
	c.state.lastStart, c.state.lastEnd, c.state.waiting = at, at.Add(time.Second), 0
	c.due(c.state.lastEnd.Add(syncEchoGrace))
	if c.trigger.retries != 0 {
		t.Fatal("the retry count was not reset")
	}
}

func TestLocalChangeWaitsForBusyPairAndSkipsCoveredChanges(t *testing.T) {
	var trigger localChangeTrigger
	start := syncTestStart
	idle := pairSyncState{eligible: true}
	trigger.due(start, 1, start, idle)
	queued := pairSyncState{eligible: true, busy: true}
	if trigger.due(start.Add(time.Minute), 1, start, queued) {
		t.Fatal("sync requested while a run was queued")
	}
	// The queued run started after the change, so it already covered it.
	covered := pairSyncState{eligible: true, lastStart: start.Add(time.Minute), lastEnd: start.Add(2 * time.Minute)}
	if trigger.due(start.Add(3*time.Minute), 1, start, covered) {
		t.Fatal("a change already covered by a run started another")
	}
}

func TestLocalChangeNeedsAutomaticSyncAndNoPause(t *testing.T) {
	start := syncTestStart
	auto := core.PairView{Pair: config.Pair{AutoSync: true}}
	review := auto
	review.Status.NeedsConfirm = true
	if !localSyncState(auto, false).eligible {
		t.Fatal("an automatic pair was not eligible")
	}
	for name, state := range map[string]pairSyncState{
		"app paused":         localSyncState(auto, true),
		"automatic sync off": localSyncState(core.PairView{}, false),
		"delete review":      localSyncState(review, false),
	} {
		var trigger localChangeTrigger
		trigger.due(start, 1, start, state)
		if trigger.due(start.Add(time.Minute), 1, start, state) {
			t.Fatalf("%s: a local change started a sync", name)
		}
	}
}
