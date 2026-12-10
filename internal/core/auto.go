package core

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"foldersync/internal/config"
)

// Automatic simultaneous transfers.
//
// Small files always run several at once: each costs a fixed number of round
// trips, so the gain is certain and needs no measurement.
//
// Large files start one at a time. When a second one waits, the run starts
// it and compares the total speed with the speed before. One more file stays
// only if the total rose clearly. The answer is remembered per pair and
// direction, and tested again after a week.
const (
	autoSmallSize  = 1 << 20 // files below this go to the small-file lane
	autoSmallFiles = 8
	autoGain       = 1.2 // total speed must rise this much to keep one more file
	autoRetest     = 7 * 24 * time.Hour
)

// Tests shorten these.
var (
	autoWindow = 5 * time.Second // how long each speed sample lasts
	autoSettle = 2 * time.Second // skipped after a file starts or ends
	autoTick   = 250 * time.Millisecond
)

// autoNote is what a pair learned about one direction.
type autoNote struct {
	Files int       `json:"files"`
	At    time.Time `json:"at"`
}

// lane admits large files, a measured number at a time.
type lane struct {
	mu       sync.Mutex
	free     *sync.Cond
	allowed  int
	limit    int
	running  int
	waiting  int
	changed  time.Time // when running or allowed last changed
	settled  bool      // the test has its answer
	testing  bool      // one more file is on trial
	baseline float64   // bytes a second before the trial
	mark     time.Time // start of the current sample
	markAt   int64
}

func newLane(allowed int, settled bool) *lane {
	l := &lane{allowed: allowed, limit: config.MaxTransferFiles, settled: settled, changed: time.Now()}
	l.free = sync.NewCond(&l.mu)
	return l
}

// enter waits for a free slot. It reports false when the run stops first.
func (l *lane) enter(ctx context.Context) bool {
	stop := context.AfterFunc(ctx, func() {
		l.mu.Lock()
		l.free.Broadcast()
		l.mu.Unlock()
	})
	defer stop()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.waiting++
	for l.running >= l.allowed && ctx.Err() == nil {
		l.free.Wait()
	}
	l.waiting--
	if ctx.Err() != nil {
		return false
	}
	l.running++
	l.changed = time.Now()
	return true
}

func (l *lane) leave() {
	l.mu.Lock()
	l.running--
	l.changed = time.Now()
	l.free.Broadcast()
	l.mu.Unlock()
}

// sample returns the speed over a full window in which no file started or
// ended. It reports false until such a window has passed.
func (l *lane) sample(now time.Time, moved int64) (float64, bool) {
	clean := l.changed.Add(autoSettle)
	if l.mark.IsZero() || l.mark.Before(clean) {
		l.mark, l.markAt = time.Time{}, 0
		if !now.Before(clean) {
			l.mark, l.markAt = now, moved
		}
		return 0, false
	}
	if now.Sub(l.mark) < autoWindow {
		return 0, false
	}
	rate := float64(moved-l.markAt) / now.Sub(l.mark).Seconds()
	l.mark = time.Time{}
	return rate, true
}

// step runs the test one tick further. It returns a line for the log and the
// number to remember, when it reached a decision.
func (l *lane) step(now time.Time, moved int64) (decided bool, kept bool, before, after float64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.settled {
		return
	}
	if !l.testing {
		if l.allowed >= l.limit {
			l.settled = true
			return true, true, 0, 0
		}
		if l.running < l.allowed || l.waiting == 0 {
			l.mark = time.Time{}
			return
		}
		rate, ok := l.sample(now, moved)
		if !ok {
			return
		}
		l.baseline, l.testing = rate, true
		l.allowed++
		l.changed = now
		l.free.Broadcast()
		return
	}
	if l.running < l.allowed {
		if l.waiting == 0 && now.Sub(l.changed) > autoSettle {
			// Nothing was left to try it with. Ask again on a later batch.
			l.testing = false
			l.allowed--
			l.changed = now
		}
		l.mark = time.Time{}
		return
	}
	rate, ok := l.sample(now, moved)
	if !ok {
		return
	}
	l.testing = false
	if rate >= autoGain*l.baseline {
		return true, true, l.baseline, rate
	}
	l.allowed--
	l.changed = now
	l.settled = true
	return true, false, l.baseline, rate
}

// autoKey names what a pair learned. A bandwidth limit changes the answer,
// so each limit has its own.
func (r *run) autoKey(upload bool) string {
	way := "download"
	if upload {
		way = "upload"
	}
	return fmt.Sprintf("auto-files|%s|%s|%d", r.pair.ID, way, r.opts.limitKBps)
}

func direction(upload bool) int {
	if upload {
		return 1
	}
	return 0
}

func (r *run) movedBytes(upload bool) *atomic.Int64 { return &r.moved[direction(upload)] }

// autoLane is the run's lane for large files in one direction.
func (r *run) autoLane(upload bool) *lane {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := direction(upload)
	if r.lanes[i] == nil {
		var note autoNote
		if r.db != nil && r.db.Note(r.autoKey(upload), &note) && note.Files >= 1 && time.Since(note.At) < autoRetest {
			r.lanes[i] = newLane(min(note.Files, config.MaxTransferFiles), true)
		} else {
			r.lanes[i] = newLane(1, false)
		}
	}
	return r.lanes[i]
}

// tune runs the large-file test until stop closes.
func (r *run) tune(l *lane, upload bool, stop <-chan struct{}) {
	tick := time.NewTicker(autoTick)
	defer tick.Stop()
	verb := "downloads"
	if upload {
		verb = "uploads"
	}
	for {
		select {
		case <-stop:
			return
		case <-r.ctx.Done():
			return
		case now := <-tick.C:
			decided, kept, before, after := l.step(now, r.movedBytes(upload).Load())
			if !decided {
				continue
			}
			l.mu.Lock()
			files, settled := l.allowed, l.settled
			l.mu.Unlock()
			switch {
			case kept && before > 0:
				r.info("automatic %s: one more large file raised the total from %s to %s, so %d now run at once", verb, formatRate(int64(before), time.Second), formatRate(int64(after), time.Second), files)
			case !kept:
				r.info("automatic %s: one more large file did not raise the total (%s before, %s with it), so %d at a time from the next file on", verb, formatRate(int64(before), time.Second), formatRate(int64(after), time.Second), files)
			}
			if settled && r.db != nil {
				r.db.SetNote(r.autoKey(upload), autoNote{Files: files, At: time.Now()})
			}
		}
	}
}

func actionSize(a fileAction) int64 {
	switch {
	case a.k == kUpload && a.l != nil:
		return a.l.Size
	case a.k == kDownload && a.r != nil:
		return a.r.Size
	}
	return 0
}

// autoBatch transfers the files include accepts, small ones several at once
// and large ones as many at once as the connection gains from.
func (r *run) autoBatch(files []fileAction, upload bool, include func(fileAction) bool, joined bool) []fileAction {
	small := make(chan fileAction, len(files))
	large := make(chan fileAction, len(files))
	rest := files[:0]
	isSmall := func(a fileAction) bool { return actionSize(a) < autoSmallSize }
	isLarge := func(a fileAction) bool { return !isSmall(a) }
	for _, a := range files {
		switch {
		case !include(a):
			rest = append(rest, a)
		case isSmall(a):
			small <- a
		default:
			large <- a
		}
	}
	close(small)
	close(large)
	l := r.autoLane(upload)
	stop := make(chan struct{})
	var tuner sync.WaitGroup
	tuner.Go(func() { r.tune(l, upload, stop) })
	var workers sync.WaitGroup
	r.startWorkers(&workers, small, autoSmallFiles, joined, isSmall, nil)
	r.startWorkers(&workers, large, l.limit, joined, isLarge, l)
	workers.Wait()
	close(stop)
	tuner.Wait()
	return rest
}
