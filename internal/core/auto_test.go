package core

import (
	"testing"
	"time"
)

// feed drives a lane's test with a made-up clock. rate gives the total
// speed for a number of running files.
func feed(l *lane, start time.Time, seconds int, moved *int64, rate func(files int) int64) (decided, kept bool, at time.Time) {
	now := start
	for range seconds * 4 {
		now = now.Add(250 * time.Millisecond)
		l.mu.Lock()
		// A waiting file takes a slot as soon as one opens.
		for l.running < l.allowed {
			l.running++
			l.changed = now
		}
		files := l.running
		l.mu.Unlock()
		*moved += rate(files) / 4
		if d, k, _, _ := l.step(now, *moved); d {
			return true, k, now
		}
	}
	return false, false, now
}

func busyLane() *lane {
	l := newLane(1, false)
	l.running, l.waiting = 1, 5
	return l
}

// A connection with a fixed ceiling gains nothing from a second large file,
// so the lane goes back to one and stops testing.
func TestAutoLaneStaysAtOneWhenTheTotalDoesNotRise(t *testing.T) {
	l := busyLane()
	var moved int64
	decided, kept, _ := feed(l, l.changed, 60, &moved, func(int) int64 { return 66 << 20 })
	if !decided || kept || l.allowed != 1 || !l.settled {
		t.Fatalf("decided %v, kept %v, allowed %d, settled %v", decided, kept, l.allowed, l.settled)
	}
}

// Each file is limited on its own up to four, so the lane climbs to four
// and stops there.
func TestAutoLaneClimbsWhileTheTotalRises(t *testing.T) {
	l := busyLane()
	var moved int64
	now := l.changed
	for range 12 {
		var decided, kept bool
		decided, kept, now = feed(l, now, 60, &moved, func(files int) int64 { return int64(min(files, 4)) * 10 << 20 })
		if !decided {
			t.Fatal("the test reached no decision")
		}
		if !kept {
			break
		}
	}
	if l.allowed != 4 || !l.settled {
		t.Fatalf("allowed %d, settled %v, want 4 and settled", l.allowed, l.settled)
	}
}

// With no second large file waiting there is nothing to test.
func TestAutoLaneDoesNotTestWithoutAWaitingFile(t *testing.T) {
	l := newLane(1, false)
	l.running = 1
	var moved int64
	if decided, _, _ := feed(l, l.changed, 60, &moved, func(int) int64 { return 10 << 20 }); decided || l.allowed != 1 || l.settled {
		t.Fatalf("decided %v, allowed %d, settled %v", decided, l.allowed, l.settled)
	}
}
