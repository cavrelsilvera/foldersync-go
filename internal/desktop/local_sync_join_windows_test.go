package desktop

import (
	"testing"
	"time"
)

// Changes during a run are handed to that run once quiet, and still lead
// to the follow-up run after it.
func TestChangesDuringARunJoinItOnceQuiet(t *testing.T) {
	start := time.Now()
	var tr localChangeTrigger
	running := pairSyncState{eligible: true, busy: true, running: true, lastStart: start}
	edit := start.Add(time.Second)
	tr.due(edit, 1, edit, running)
	if tr.joinDue(edit.Add(time.Second), running) {
		t.Fatal("handed to the run before the quiet period")
	}
	if !tr.joinDue(edit.Add(localQuietPeriod), running) {
		t.Fatal("not handed to the running sync after the quiet period")
	}
	if tr.joinDue(edit.Add(2*localQuietPeriod), running) {
		t.Error("handed to the run twice")
	}
	end := edit.Add(time.Minute)
	finished := pairSyncState{eligible: true, lastStart: start, lastEnd: end, transferred: 3}
	if !tr.due(end.Add(syncEchoGrace+localQuietPeriod), 1, edit, finished) || !tr.followUp {
		t.Error("no follow-up run after the run that took the change")
	}
}
