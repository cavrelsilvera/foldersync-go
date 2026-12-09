package desktop

import (
	"fmt"
	"strings"
	"time"

	"foldersync/internal/core"
)

// runProgress reads a pair's running sync progress; screenshots replace it.
var runProgress = func(app *core.App, id string) (done, total int64, ok bool) { return app.RunProgress(id) }

// runEstimate follows one running sync for its percentage and time left.
type runEstimate struct {
	percent  int
	done     int64
	sampled  time.Time
	rate     float64 // bytes per second, smoothed
	samples  int
	secsLeft float64
}

// runStatus is the card's status while a pair syncs, such as
// "Auto-syncing: 85% | 28 secs. left." It reports false when no files move.
func (d *desktop) runStatus(pair core.PairView, label string, now time.Time) (string, bool) {
	done, total, ok := runProgress(d.app, pair.ID)
	if !pair.Status.Running || !ok || total <= 0 {
		delete(d.runEstimates, pair.ID)
		return "", false
	}
	if d.runEstimates == nil {
		d.runEstimates = map[string]*runEstimate{}
	}
	e := d.runEstimates[pair.ID]
	if e == nil {
		e = &runEstimate{done: done, sampled: now}
		d.runEstimates[pair.ID] = e
	}
	// The percentage never goes back, also when files join the run.
	e.percent = max(int(done*100/total), e.percent)
	if elapsed := now.Sub(e.sampled).Seconds(); elapsed >= 0.5 {
		rate := float64(max(done-e.done, 0)) / elapsed
		if e.samples == 0 {
			e.rate = rate
		} else {
			e.rate = 0.8*e.rate + 0.2*rate
		}
		e.samples++
		e.done, e.sampled = done, now
		if e.rate > 0 {
			left := float64(total-done) / e.rate
			if e.secsLeft > 0 {
				left = 0.7*e.secsLeft + 0.3*left // keeps the countdown steady
			}
			e.secsLeft = left
		}
	}
	status := fmt.Sprintf("%s: %d%%", label, e.percent)
	if e.samples >= 2 && e.rate > 0 && done < total {
		status += " | " + timeLeftText(e.secsLeft)
	}
	return status, true
}

// timeLeftText says how long is left in words: "28 secs. left.",
// "4 mins. left.", "1 hr. 12 mins. left."
func timeLeftText(seconds float64) string {
	s := max(int(seconds+0.5), 1)
	unit := func(n int, one, many string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %s", n, many)
	}
	var parts []string
	switch {
	case s < 60:
		parts = append(parts, unit(s, "sec.", "secs."))
	case s < 3570:
		parts = append(parts, unit((s+30)/60, "min.", "mins."))
	default:
		h, m := s/3600, (s%3600+30)/60
		if m == 60 {
			h, m = h+1, 0
		}
		parts = append(parts, unit(h, "hr.", "hrs."))
		if m > 0 {
			parts = append(parts, unit(m, "min.", "mins."))
		}
	}
	return strings.Join(parts, " ") + " left."
}
