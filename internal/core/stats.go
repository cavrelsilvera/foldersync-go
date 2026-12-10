package core

import (
	"fmt"
	"math"
	"time"
)

// FormatSize writes a byte count the way the Transfers list shows it:
// whole bytes below 1 KiB, then one decimal in KiB, MiB, GiB and up.
func FormatSize(bytes int64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%d B", bytes)
	}
	value := float64(bytes)
	for _, unit := range []string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"} {
		value /= 1024
		if value < 1024 {
			return fmt.Sprintf("%.1f %s", value, unit)
		}
	}
	return fmt.Sprintf("%d B", bytes)
}

// minRateTime is the shortest time a speed is worked out for; below it the
// clock says more about scheduling than about the line.
const minRateTime = 50 * time.Millisecond

// formatDuration writes how long a transfer took: tenths of a second under a
// minute, then minutes and seconds, then hours and minutes.
func formatDuration(d time.Duration) string {
	if d < minRateTime {
		return "<0.1 s"
	}
	if tenths := math.Round(d.Seconds() * 10); tenths < 600 {
		return fmt.Sprintf("%.1f s", tenths/10)
	}
	s := int64(math.Round(d.Seconds()))
	if s < 3600 {
		return fmt.Sprintf("%d min %02d s", s/60, s%60)
	}
	return fmt.Sprintf("%d h %d min", s/3600, s/60%60)
}

// formatRate is the average speed of bytes sent in d, or "" when d is too
// short to measure.
func formatRate(bytes int64, d time.Duration) string {
	if d < minRateTime {
		return ""
	}
	return FormatSize(int64(float64(bytes)/d.Seconds())) + "/s"
}

// AverageSpeed is the bytes per second a finished transfer sent. ok is false
// for failed, stopped and empty transfers and for ones too short to measure.
func (v TransferView) AverageSpeed() (speed int64, ok bool) {
	d := v.Finished.Sub(v.Started)
	sent := v.Size - min(max(v.ResumeBytes, 0), v.Size)
	if v.Finished.IsZero() || v.Error != "" || v.Stopped || sent <= 0 || d < minRateTime {
		return 0, false
	}
	return int64(float64(sent) / d.Seconds()), true
}

// transferStats describes one finished file: the bytes this attempt sent,
// the time it took and the average speed. resumed is where the attempt
// started in a file of size bytes.
func transferStats(size, resumed int64, d time.Duration) string {
	if size <= 0 {
		return "0 B"
	}
	sent := size - min(max(resumed, 0), size)
	text := FormatSize(sent)
	if resumed > 0 {
		text += " of " + FormatSize(size)
	}
	text += " in " + formatDuration(d)
	if rate := formatRate(sent, d); rate != "" {
		text += ", " + rate
	}
	if resumed > 0 {
		text += " (resumed)"
	}
	return text
}

// directionTotal adds up the files one direction finished in a run. The
// span runs from the first start to the last finish, so files sent side by
// side give the real line speed rather than a sum of per-file times.
type directionTotal struct {
	bytes       int64
	first, last time.Time
	files       int
}

func (t *directionTotal) add(bytes int64, began, ended time.Time) {
	if t.files == 0 || began.Before(t.first) {
		t.first = began
	}
	if ended.After(t.last) {
		t.last = ended
	}
	t.bytes += bytes
	t.files++
}

func (t directionTotal) text(verb string) string {
	d := t.last.Sub(t.first)
	text := fmt.Sprintf("%s %s in %s", verb, FormatSize(t.bytes), formatDuration(d))
	if rate := formatRate(t.bytes, d); rate != "" {
		text += " (" + rate + ")"
	}
	return text
}

// transferTotals is the suffix of a run's finished line, or "" when the run
// finished no transfer.
func (s Summary) transferTotals() string {
	text := ""
	if s.up.files > 0 {
		text = s.up.text("uploaded")
	}
	if s.down.files > 0 {
		if text != "" {
			text += ", "
		}
		text += s.down.text("downloaded")
	}
	if text == "" {
		return ""
	}
	return "; " + text
}

// transferDone counts a finished file, adds it to the run totals and logs
// its size, time and speed.
func (r *run) transferDone(rel string, upload bool, size int64, progress *transferProgress, began time.Time) {
	ended := time.Now()
	resumed := progress.resumedAt()
	sent := max(size-max(resumed, 0), 0)
	verb := "downloaded"
	r.mu.Lock()
	if upload {
		verb = "uploaded"
		r.sum.Uploaded++
		r.sum.up.add(sent, began, ended)
	} else {
		r.sum.Downloaded++
		r.sum.down.add(sent, began, ended)
	}
	r.mu.Unlock()
	r.info("%s %s: %s", verb, rel, transferStats(size, resumed, ended.Sub(began)))
}
