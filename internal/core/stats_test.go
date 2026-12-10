package core

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"foldersync/internal/remote"
)

func TestTransferStatsText(t *testing.T) {
	for _, c := range []struct {
		size, resumed int64
		d             time.Duration
		want          string
	}{
		{0, 0, time.Second, "0 B"},
		{12, 0, 3 * time.Millisecond, "12 B in <0.1 s"},
		{20987904, 0, 4200 * time.Millisecond, "20.0 MiB in 4.2 s, 4.8 MiB/s"},
		{1536, 0, 800 * time.Millisecond, "1.5 KiB in 0.8 s, 1.9 KiB/s"},
		{3 << 30, 0, 65 * time.Second, "3.0 GiB in 1 min 05 s, 47.3 MiB/s"},
		{120 << 30, 2 << 30, 41*time.Minute + 12*time.Second, "118.0 GiB of 120.0 GiB in 41 min 12 s, 48.9 MiB/s (resumed)"},
		{8 << 30, 0, time.Hour + 54*time.Minute, "8.0 GiB in 1 h 54 min, 1.2 MiB/s"},
	} {
		if got := transferStats(c.size, c.resumed, c.d); got != c.want {
			t.Errorf("transferStats(%d, %d, %v) = %q, want %q", c.size, c.resumed, c.d, got, c.want)
		}
	}
}

func TestFormatDurationAndSize(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0: "<0.1 s", 49 * time.Millisecond: "<0.1 s", 50 * time.Millisecond: "0.1 s",
		59960 * time.Millisecond: "1 min 00 s", 3599600 * time.Millisecond: "1 h 0 min",
	} {
		if got := formatDuration(d); got != want {
			t.Errorf("formatDuration(%v) = %q, want %q", d, got, want)
		}
	}
	for n, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KiB", 300 << 20: "300.0 MiB"} {
		if got := FormatSize(n); got != want {
			t.Errorf("FormatSize(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestRunTotalsCoverTheSpanOfParallelFiles(t *testing.T) {
	start := time.Now()
	var s Summary
	s.up.add(60<<20, start, start.Add(6*time.Second))
	s.up.add(40<<20, start.Add(time.Second), start.Add(10*time.Second))
	if got, want := s.transferTotals(), "; uploaded 100.0 MiB in 10.0 s (10.0 MiB/s)"; got != want {
		t.Fatalf("totals = %q, want %q", got, want)
	}
	if got := (Summary{}).transferTotals(); got != "" {
		t.Fatalf("a run without transfers got %q", got)
	}
}

func TestLogLinesRecordSizeTimeAndSpeed(t *testing.T) {
	e := newEnv(t)
	e.write(e.locPath("a.txt"), strings.Repeat("a", 3000))
	e.write(e.locPath("b.txt"), "bb")
	app, p := newApp(t, e, nil)
	runOnce(t, app, p.ID)
	e.write(e.nasPath("a.txt"), strings.Repeat("c", 5000))
	runOnce(t, app, p.ID)

	var lines []string
	for _, entry := range app.Logs(0) {
		lines = append(lines, entry.Msg)
	}
	text := strings.Join(lines, "\n")
	t.Logf("log:\n%s", text)
	for _, pattern := range []string{
		`(?m)^uploaded a\.txt: 2\.9 KiB in (<0\.1 s|\d+\.\d s(, \d+\.\d [KMG]iB/s)?)$`,
		`(?m)^uploaded b\.txt: 2 B in `,
		`(?m)^downloaded a\.txt: 4\.9 KiB in `,
		`(?m)^sync finished: 2 up, 0 down, 0 deleted, 0 conflicts, 0 errors; uploaded 2\.9 KiB in \S+ s`,
		`(?m)^sync finished: 0 up, 1 down, 0 deleted, 0 conflicts, 0 errors; downloaded 4\.9 KiB in \S+ s`,
	} {
		if !regexp.MustCompile(pattern).MatchString(text) {
			t.Errorf("no log line matches %s", pattern)
		}
	}
}

type datedClient struct{ remote.Client }

func (datedClient) DateWarning() string { return "this FTP server cannot set modified dates" }

func TestDateWarningShowsOncePerConnection(t *testing.T) {
	e := newEnv(t)
	app, p := newApp(t, e, nil)
	c := datedClient{e.c}
	app.warnDatesOnce(c, p)
	app.warnDatesOnce(c, p)
	other := p
	other.ConnectionID = "second"
	app.warnDatesOnce(c, other)
	warnings := 0
	for _, entry := range app.Logs(0) {
		if entry.Level == "warn" && strings.Contains(entry.Msg, "cannot set modified dates") {
			warnings++
		}
	}
	if warnings != 2 {
		t.Fatalf("got %d date warnings for two runs on one connection and one on another, want 2", warnings)
	}
}
