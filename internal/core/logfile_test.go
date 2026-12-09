package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLogRollsDailyAndKeepsEveryLine(t *testing.T) {
	dir := t.TempDir()
	clock := time.Date(2026, 12, 6, 23, 59, 50, 0, time.Local)
	now = func() time.Time { return clock }
	defer func() { now = time.Now }()
	// A log left by an older build, with lines of two earlier days.
	os.WriteFile(filepath.Join(dir, logName), []byte(
		"2026-11-30 08:00:00 info  [A] old one\n"+
			"2026-12-05 09:00:00 error [B] old two\n  continued line\n"+
			"2026-12-06 10:00:00 info  [A] today\n"), 0o600)
	a, err := Open(dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }
	if got := read(filepath.Join(dir, "logs", "2026", "Nov", "2026-11-30", logName)); got != "2026-11-30 08:00:00 info  [A] old one\n" {
		t.Fatalf("Nov 30 archive: %q", got)
	}
	if got := read(filepath.Join(dir, "logs", "2026", "Dec", "2026-12-05", logName)); !strings.Contains(got, "old two\n  continued line\n") {
		t.Fatalf("Dec 5 archive: %q", got)
	}
	if got := read(a.LogFile()); got != "2026-12-06 10:00:00 info  [A] today\n" {
		t.Fatalf("current log: %q", got)
	}
	a.Log("A", "info", "before midnight")
	clock = clock.Add(20 * time.Second) // 00:00:10 on Dec 7
	a.Log("B", "warn", "after midnight")
	if got := read(filepath.Join(dir, "logs", "2026", "Dec", "2026-12-06", logName)); !strings.HasSuffix(got, "[A] before midnight\n") || !strings.Contains(got, "[A] today") {
		t.Fatalf("Dec 6 archive: %q", got)
	}
	if got := read(a.LogFile()); got != "2026-12-07 00:00:10 warn  [B] after midnight\n" {
		t.Fatalf("current log after the roll: %q", got)
	}
	li := a.LogInfo()
	if len(li.Days) != 3 || li.Days[0] != "2026-12-06" || li.KeepDays != 90 || li.Today != "2026-12-07" {
		t.Fatalf("log info: %+v", li)
	}
	var sb strings.Builder
	if err := a.WriteLog(&sb, "2026-12-05", "B", true); err != nil || !strings.Contains(sb.String(), "old two\n  continued line\n") {
		t.Fatalf("filtered day: %q %v", sb.String(), err)
	}
	sb.Reset()
	a.WriteLog(&sb, "2026-12-06", "B", false)
	if sb.String() != "" {
		t.Fatalf("pair filter let other pairs through: %q", sb.String())
	}
	// Retention: 5 days from Dec 7 removes Nov 30 and keeps Dec 5 and 6.
	if err := a.SetLogKeep(5); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "logs", "2026", "Nov")); !os.IsNotExist(err) {
		t.Fatal("the November folder must be gone")
	}
	if li := a.LogInfo(); len(li.Days) != 2 || li.KeepDays != 5 {
		t.Fatalf("after purge: %+v", li)
	}
	if err := a.SetLogKeep(0); err != nil || a.LogInfo().KeepDays != 0 {
		t.Fatal("0 must mean keep all")
	}
}

func TestClearLogClearsOnlyTheSelectedDayAndKeepsWriting(t *testing.T) {
	dir := t.TempDir()
	clock := time.Date(2026, 12, 6, 23, 59, 50, 0, time.Local)
	now = func() time.Time { return clock }
	defer func() { now = time.Now }()
	app, err := Open(dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	app.Log("Pair", "info", "previous day")
	clock = clock.Add(time.Minute)
	app.Log("Pair", "info", "today before clear")
	today, cursor := app.LogCursor()
	if err := app.ClearLog(today); err != nil {
		t.Fatal(err)
	}
	if _, next := app.LogCursor(); next <= cursor {
		t.Fatal("clearing the log must advance its cursor")
	}
	if entries := app.Logs(0); len(entries) != 1 || entries[0].Msg != "previous day" {
		t.Fatalf("wrong entries survived clear: %+v", entries)
	}
	app.Log("Pair", "info", "today after clear")
	read := func(day string) string {
		t.Helper()
		var b strings.Builder
		if err := app.WriteLog(&b, day, "", false); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	if !strings.Contains(read("2026-12-06"), "previous day") {
		t.Fatal("clearing today changed the archive")
	}
	if err := app.ClearLog("2026-12-06"); err != nil {
		t.Fatal(err)
	}
	if read("2026-12-06") != "" || !strings.Contains(read(today), "today after clear") ||
		strings.Contains(read(today), "today before clear") {
		t.Fatal("clearing an archive affected today's entries or stopped logging")
	}
}
