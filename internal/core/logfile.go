package core

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"foldersync/internal/config"
)

// The log of the current day is <data folder>/foldersync.log. Older days move
// to <data folder>/logs/<year>/<month>/<year-month-day>/foldersync.log, for
// example logs/2026/Dec/2026-12-06/foldersync.log.

const (
	logName        = "foldersync.log"
	defaultLogKeep = 90
	dayLayout      = "2006-01-02"
)

var now = time.Now // replaced in tests

// LogFile returns the path of the current log.
func (a *App) LogFile() string { return filepath.Join(a.Dir, logName) }

// LogArchive returns the folder that holds the logs of earlier days.
func (a *App) LogArchive() string { return filepath.Join(a.Dir, "logs") }

func archivePath(root, day string) string {
	t, err := time.Parse(dayLayout, day)
	if err != nil {
		return ""
	}
	return filepath.Join(root, t.Format("2006"), t.Format("Jan"), day, logName)
}

// lineDay returns the day a log line belongs to, or "" for a line without a date.
func lineDay(line string) string {
	if len(line) < len(dayLayout) {
		return ""
	}
	if _, err := time.Parse(dayLayout, line[:len(dayLayout)]); err != nil {
		return ""
	}
	return line[:len(dayLayout)]
}

// archiveOldLines moves every line of an earlier day out of the current log
// into the archive file of that day. Lines of today stay. A line reaches its
// archive file before the current log is rewritten, so a crash in between
// can duplicate lines but cannot lose any.
func archiveOldLines(cur, root, today string) error {
	in, err := os.Open(cur)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer in.Close()
	outs := map[string]*os.File{}
	defer func() {
		for _, f := range outs {
			f.Close()
		}
	}()
	var keep strings.Builder
	moved := false
	day := ""
	rd := bufio.NewReaderSize(in, 64<<10)
	for {
		line, rerr := rd.ReadString('\n')
		if line != "" {
			if d := lineDay(line); d != "" {
				day = d
			}
			if !strings.HasSuffix(line, "\n") {
				line += "\n"
			}
			if day == "" || day >= today {
				keep.WriteString(line)
			} else {
				f := outs[day]
				if f == nil {
					p := archivePath(root, day)
					if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
						return err
					}
					if f, err = os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err != nil {
						return err
					}
					outs[day] = f
				}
				if _, err := f.WriteString(line); err != nil {
					return err
				}
				moved = true
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	if !moved {
		return nil
	}
	for _, f := range outs {
		if err := f.Sync(); err != nil {
			return err
		}
	}
	in.Close()
	tmp := cur + ".new"
	if err := os.WriteFile(tmp, []byte(keep.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, cur)
}

// purgeLogs removes archived days older than keep days. It deletes only
// folders that carry a date as their name, and only below the archive root.
func purgeLogs(root string, keep int, today time.Time) {
	if keep <= 0 {
		return
	}
	limit := today.AddDate(0, 0, -keep).Format(dayLayout)
	years, _ := os.ReadDir(root)
	for _, y := range years {
		months, _ := os.ReadDir(filepath.Join(root, y.Name()))
		for _, m := range months {
			mdir := filepath.Join(root, y.Name(), m.Name())
			days, _ := os.ReadDir(mdir)
			for _, d := range days {
				if _, err := time.Parse(dayLayout, d.Name()); err == nil && d.IsDir() && d.Name() < limit {
					os.Remove(filepath.Join(mdir, d.Name(), logName))
					os.Remove(filepath.Join(mdir, d.Name()))
				}
			}
			os.Remove(mdir) // succeeds only when empty
		}
		os.Remove(filepath.Join(root, y.Name()))
	}
}

func keepDays(cfg config.Config) int {
	switch {
	case cfg.LogKeepDays < 0:
		return 0 // keep forever
	case cfg.LogKeepDays == 0:
		return defaultLogKeep
	}
	return cfg.LogKeepDays
}

// openLog archives earlier days and opens the current log. The caller holds logMu.
func (a *App) openLog() {
	if a.logF != nil {
		a.logF.Close()
		a.logF = nil
	}
	t := now()
	today := t.Format(dayLayout)
	if err := archiveOldLines(a.LogFile(), a.LogArchive(), today); err != nil {
		a.logNote = "could not archive the log of earlier days: " + err.Error()
	} else {
		a.logNote = ""
	}
	a.logDay = today
	a.logF, _ = os.OpenFile(a.LogFile(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	purgeLogs(a.LogArchive(), keepDays(a.cfg.Get()), t)
}

// rollLog starts a new log file when the day has changed.
func (a *App) rollLog() {
	a.logMu.Lock()
	defer a.logMu.Unlock()
	if now().Format(dayLayout) != a.logDay {
		a.openLog()
	}
}

// LogInfo describes where the logs are, for the page.
type LogInfo struct {
	File     string   `json:"file"`
	Archive  string   `json:"archive"`
	Today    string   `json:"today"`
	Days     []string `json:"days"`     // archived days, newest first
	KeepDays int      `json:"keepDays"` // 0 = keep forever
	Note     string   `json:"note"`
	Ignored  []string `json:"ignored"`
}

func (a *App) LogInfo() LogInfo {
	a.logMu.Lock()
	li := LogInfo{File: a.LogFile(), Archive: a.LogArchive(), Today: a.logDay, Note: a.logNote, Days: []string{}, Ignored: IgnoredNames()}
	a.logMu.Unlock()
	li.KeepDays = keepDays(a.cfg.Get())
	m, _ := filepath.Glob(filepath.Join(a.LogArchive(), "*", "*", "*", logName))
	for _, p := range m {
		d := filepath.Base(filepath.Dir(p))
		if _, err := time.Parse(dayLayout, d); err == nil {
			li.Days = append(li.Days, d)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(li.Days)))
	return li
}

// SetLogKeep sets how many days of archived logs stay. 0 keeps them forever.
func (a *App) SetLogKeep(days int) error {
	if days < 0 || days > 3650 {
		return fmt.Errorf("the number of days must lie between 0 and 3650")
	}
	stored := days
	if days == 0 {
		stored = -1
	}
	if err := a.cfg.Update(func(c *config.Config) error { c.LogKeepDays = stored; return nil }); err != nil {
		return err
	}
	a.logMu.Lock()
	purgeLogs(a.LogArchive(), days, now())
	a.logMu.Unlock()
	return nil
}

// SetInterfaceFont stores the typeface of the windows; "" is the default.
func (a *App) SetInterfaceFont(name string) error {
	if name != "" && !slices.Contains(config.InterfaceFonts, name) {
		return fmt.Errorf("unknown interface font %q", name)
	}
	if name == config.DefaultInterfaceFont {
		name = ""
	}
	return a.cfg.Update(func(c *config.Config) error { c.InterfaceFont = name; return nil })
}

// SetTheme stores the color theme: "" (light), dark, system or schedule.
func (a *App) SetTheme(theme string) error {
	switch theme {
	case "", config.ThemeDark, config.ThemeSystem, config.ThemeSchedule:
	default:
		return fmt.Errorf("unknown theme %q", theme)
	}
	return a.cfg.Update(func(c *config.Config) error { c.Theme = theme; return nil })
}

// SetThemeTimes stores when the schedule theme turns light and dark, as 15:04.
func (a *App) SetThemeTimes(lightFrom, darkFrom string) error {
	for _, clock := range []string{lightFrom, darkFrom} {
		if _, ok := config.ClockMinutes(clock); !ok {
			return fmt.Errorf("%q is not a time like 07:00", clock)
		}
	}
	return a.cfg.Update(func(c *config.Config) error {
		c.ThemeLightFrom, c.ThemeDarkFrom = lightFrom, darkFrom
		return nil
	})
}

// LogPath returns the log file of a day ("" or today = the current log).
func (a *App) LogPath(day string) (string, error) {
	a.logMu.Lock()
	today := a.logDay
	a.logMu.Unlock()
	if day == "" || day == today {
		return a.LogFile(), nil
	}
	p := archivePath(a.LogArchive(), day)
	if p == "" {
		return "", fmt.Errorf("%q is not a day", day)
	}
	return p, nil
}

// ClearLog empties the selected day's log, keeping the log file available
// for future writes. A dated request still targets the same day after rollover.
func (a *App) ClearLog(day string) error {
	a.logMu.Lock()
	defer a.logMu.Unlock()
	if now().Format(dayLayout) != a.logDay {
		a.openLog()
	}
	file := a.LogFile()
	if day == "" {
		day = a.logDay
	}
	if day == a.logDay {
		if a.logNote != "" {
			return errors.New(a.logNote)
		}
	} else {
		file = archivePath(a.LogArchive(), day)
		if file == "" {
			return fmt.Errorf("%q is not a day", day)
		}
	}
	f, err := os.OpenFile(file, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if err := f.Truncate(0); err != nil {
		f.Close()
		return err
	}
	a.logs = slices.DeleteFunc(a.logs, func(entry LogEntry) bool { return entry.Time.Format(dayLayout) == day })
	a.seq++
	return f.Close()
}

// WriteLog copies the log of a day to w. pair and problems narrow it down:
// pair keeps the lines of one folder pair, problems drops the info lines.
func (a *App) WriteLog(w io.Writer, day, pair string, problems bool) error {
	p, err := a.LogPath(day)
	if err != nil {
		return err
	}
	f, err := os.Open(p)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("there is no log for that day")
		}
		return err
	}
	defer f.Close()
	if pair == "" && !problems {
		_, err = io.Copy(w, f)
		return err
	}
	tag := "[" + pair + "] "
	rd := bufio.NewReaderSize(f, 64<<10)
	include := false
	for {
		line, rerr := rd.ReadString('\n')
		if line != "" {
			// "2006-01-02 15:04:05 level [pair] message", level padded to 5
			if len(line) > 26 && lineDay(line) != "" && line[26] == '[' {
				include = (!problems || strings.TrimSpace(line[20:25]) != "info") &&
					(pair == "" || strings.HasPrefix(line[26:], tag))
			}
			if include {
				if _, err := io.WriteString(w, line); err != nil {
					return err
				}
			}
		}
		if rerr != nil {
			return nil
		}
	}
}
