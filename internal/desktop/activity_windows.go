package desktop

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"

	"foldersync/internal/core"
)

type activityPage struct {
	owner                 *desktop
	days, pairs           *walk.ComboBox
	problems              *walk.CheckBox
	search                *walk.LineEdit
	table                 *walk.TableView
	detail                *walk.TextEdit
	message               *walk.Label
	reload, export, clear *walk.PushButton
	dayValues, pairValues []string
	job                   uiJob
	loaded                bool
	lastDay               string
	lastSequence          int64
	applyingFilters       bool
	entries               []activityEntry
	model                 activityModel
	note                  string
	truncated             bool
	ledger                *ledger
}

type activityEntry struct {
	clock, level, pair, message string
	raw                         string
}

type activityModel struct {
	walk.TableModelBase
	rows []activityEntry
}

func (m *activityModel) RowCount() int { return len(m.rows) }
func (m *activityModel) Value(row, column int) any {
	e := m.rows[row]
	return [4]string{e.clock, e.level, e.pair, e.message}[column]
}

func (p *activityPage) page() ui.TabPage {
	p.ledger = newLedger(p.cell)
	return ui.TabPage{Title: "Activity", Layout: ui.VBox{Margins: pageMargins, Spacing: 8}, Children: []ui.Widget{
		ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 8}, Children: []ui.Widget{
			ui.Label{Text: "Day"},
			ui.ComboBox{AssignTo: &p.days, Model: []string{"Today"}, OnCurrentIndexChanged: p.filtersChanged, MinSize: ui.Size{Width: 124}},
			ui.Label{Text: "Pair"},
			ui.ComboBox{AssignTo: &p.pairs, Model: []string{"All pairs"}, OnCurrentIndexChanged: p.filtersChanged, MinSize: ui.Size{Width: 124}},
			ui.CheckBox{AssignTo: &p.problems, Text: "Warnings and errors", OnCheckedChanged: p.filtersChanged},
			ui.LineEdit{AssignTo: &p.search, CueBanner: "Find in displayed entries", MinSize: ui.Size{Width: 120}, OnTextChanged: p.applyEntries},
			ui.HSpacer{},
			ui.PushButton{AssignTo: &p.reload, Text: "Refresh", OnClicked: func() { p.refresh(false) }},
			ui.PushButton{AssignTo: &p.export, Text: "Save log…", Font: primaryFont, OnClicked: p.exportLog},
			ui.PushButton{AssignTo: &p.clear, Text: "Clear log…", OnClicked: p.clearLog,
				ToolTipText: "Clear all entries for the selected day."},
		}},
		ui.TableView{
			AssignTo: &p.table, Model: &p.model, ColumnsSizable: true, StyleCell: p.ledger.styleCell,
			CustomHeaderHeight: systemHeaderHeight(), StretchFactor: 10, MinSize: ui.Size{Height: tableFloor(activityRowHeight)},
			LastColumnStretched: true, OnCurrentIndexChanged: p.showEntry,
			Columns: []ui.TableViewColumn{{Title: "Time", Width: 116}, {Title: "Level", Width: 94},
				{Title: "Pair", Width: 175}, {Title: "Event", Width: 620}},
		},
		ui.Label{AssignTo: &p.message, NoPrefix: true, TextColor: mutedText},
		ui.Composite{MaxSize: ui.Size{Height: 130}, Layout: ui.VBox{Margins: ui.Margins{Top: 8}, Spacing: 4}, Children: []ui.Widget{
			ui.Label{Text: "Entry details", TextColor: mutedText},
			ui.TextEdit{AssignTo: &p.detail, ReadOnly: true, VScroll: true, MinSize: ui.Size{Height: 72}, MaxSize: ui.Size{Height: 90},
				Background: ui.SolidColorBrush{Color: base100}},
		}},
	}}
}

func (p *activityPage) refresh(live bool) {
	if p.job.active {
		return
	}
	p.loaded = true
	dayIndex, pairIndex := max(0, p.days.CurrentIndex()), max(0, p.pairs.CurrentIndex())
	var day, pair string
	if dayIndex < len(p.dayValues) {
		day = p.dayValues[dayIndex]
	}
	if pairIndex < len(p.pairValues) {
		pair = p.pairValues[pairIndex]
	}
	logDay, logSequence := p.owner.app.LogCursor()
	if live && (day != "" || (p.lastDay == logDay && p.lastSequence == logSequence)) {
		return
	}
	if !live {
		p.message.SetText("Reading activity log…")
	}
	problems := p.problems.Checked()
	p.job.start(p.owner.window, func() func() {
		info := p.owner.app.LogInfo()
		allDays := append([]string{""}, info.Days...)
		names := []string{}
		for _, folderPair := range p.owner.app.Config().Pairs {
			names = append(names, folderPair.Name)
		}
		slices.Sort(names)
		allPairs := append([]string{""}, slices.Compact(names)...)
		if !slices.Contains(allDays, day) {
			day = ""
		}
		if !slices.Contains(allPairs, pair) {
			pair = ""
		}
		var preview logPreview
		err := p.owner.app.WriteLog(&preview, day, pair, problems)
		entries := preview.entries()
		return func() {
			p.applyingFilters = true
			if !slices.Equal(p.dayValues, allDays) {
				p.dayValues = allDays
				p.days.SetModel(append([]string{"Today"}, allDays[1:]...))
			}
			if !slices.Equal(p.pairValues, allPairs) {
				p.pairValues = allPairs
				p.pairs.SetModel(append([]string{"All pairs"}, allPairs[1:]...))
			}
			p.days.SetCurrentIndex(slices.Index(allDays, day))
			p.pairs.SetCurrentIndex(slices.Index(allPairs, pair))
			p.applyingFilters = false
			p.entries, p.truncated, p.note = entries, preview.truncated, info.Note
			if err != nil {
				p.note = err.Error()
			} else {
				p.lastDay, p.lastSequence = logDay, logSequence
			}
			p.applyEntries()
			p.updateControls()
		}
	})
	p.updateControls()
}

func (p *activityPage) filtersChanged() {
	if p.loaded && !p.applyingFilters {
		p.refresh(false)
	}
}

func (p *activityPage) applyEntries() {
	if p.table == nil || p.detail == nil || p.message == nil {
		return
	}
	query := strings.ToLower(strings.TrimSpace(p.search.Text()))
	rows := p.entries
	if query != "" {
		rows = slices.DeleteFunc(slices.Clone(rows), func(entry activityEntry) bool {
			return !strings.Contains(strings.ToLower(entry.raw), query)
		})
	}
	if !slices.Equal(rows, p.model.rows) {
		index := 0
		if current := p.table.CurrentIndex(); current > 0 && current < len(p.model.rows) {
			index = max(0, slices.Index(rows, p.model.rows[current]))
		}
		p.model.rows = rows
		p.ledger.fit(len(rows), activityRowHeight)
		p.model.PublishRowsReset()
		if len(rows) == 0 {
			index = -1
		}
		p.table.SetCurrentIndex(index)
	}
	status := fmt.Sprintf("%d entries shown", len(rows))
	switch {
	case p.note != "":
		status = p.note
	case len(rows) == 0:
		status = "No activity entries match."
	case p.truncated:
		status += ", latest entries only"
	}
	p.message.SetText(status)
	p.showEntry()
}

func (p *activityPage) showEntry() {
	if p.detail == nil || p.table == nil {
		return
	}
	text := ""
	if i := p.table.CurrentIndex(); i >= 0 && i < len(p.model.rows) {
		text = p.model.rows[i].raw
	}
	if p.detail.Text() != text {
		p.detail.SetText(text)
	}
}

func (p *activityPage) updateControls() {
	idle := !p.job.active
	for _, control := range []walk.Widget{p.days, p.pairs, p.problems, p.reload, p.export, p.clear} {
		control.SetEnabled(idle)
	}
}

func (p *activityPage) clearLog() {
	if p.job.active || len(p.dayValues) == 0 {
		return
	}
	day := p.dayValues[max(0, p.days.CurrentIndex())]
	if day == "" {
		day, _ = p.owner.app.LogCursor()
	}
	if !confirm(p.owner.window, "Clear activity log?", fmt.Sprintf("Permanently clear all activity entries for %s? This includes every pair and log level for that day.", day)) {
		return
	}
	p.job.start(p.owner.window, func() func() {
		err := p.owner.app.ClearLog(day)
		return func() {
			p.updateControls()
			if err != nil {
				p.message.SetText("Could not clear the log. " + err.Error())
				return
			}
			p.refresh(false)
		}
	})
	p.updateControls()
}

func (p *activityPage) exportLog() {
	if p.job.active || len(p.dayValues) == 0 || len(p.pairValues) == 0 {
		return
	}
	day := p.dayValues[max(0, p.days.CurrentIndex())]
	pair := p.pairValues[max(0, p.pairs.CurrentIndex())]
	problems := p.problems.Checked()
	logPath, err := p.owner.app.LogPath(day)
	if err != nil {
		p.message.SetText(err.Error())
		return
	}
	file := walk.FileDialog{Title: "Save activity log", FilePath: "foldersync-activity.log", Filter: "Log files (*.log)|*.log|All files (*.*)|*.*"}
	ok, err := file.ShowSave(p.owner.window)
	if err != nil {
		p.message.SetText(err.Error())
		return
	}
	if !ok {
		return
	}
	p.message.SetText("Saving activity log…")
	p.job.start(p.owner.window, func() func() {
		err := p.writeExport(file.FilePath, logPath, day, pair, problems)
		return func() {
			if err != nil {
				p.message.SetText(err.Error())
			} else {
				p.message.SetText("Saved " + file.FilePath)
			}
			p.updateControls()
		}
	})
	p.updateControls()
}

func (p *activityPage) writeExport(destination, logPath, day, pair string, problems bool) error {
	if target, err := os.Stat(destination); err == nil {
		for _, source := range []string{logPath, p.owner.app.LogFile()} {
			if log, err := os.Stat(source); err == nil && os.SameFile(log, target) {
				return errors.New("Choose a different file for the saved copy.")
			}
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(destination), ".foldersync-log-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	writeErr := p.owner.app.WriteLog(tmp, day, pair, problems)
	closeErr := tmp.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return fmt.Errorf("cannot save the log: %w", err)
	}
	return os.Rename(tmp.Name(), destination)
}

type logPreview struct {
	data      []byte
	truncated bool
}

func (p *logPreview) Write(data []byte) (int, error) {
	const limit = 128 << 10
	size := len(data)
	if size >= limit {
		p.truncated = p.truncated || size > limit || len(p.data) > 0
		p.data = append(p.data[:0], data[size-limit:]...)
		return size, nil
	}
	if trim := len(p.data) + size - limit; trim > 0 {
		p.truncated = true
		p.data = p.data[:copy(p.data, p.data[trim:])]
	}
	p.data = append(p.data, data...)
	return size, nil
}

func (p *logPreview) entries() []activityEntry {
	text := strings.ReplaceAll(string(p.data), "\r\n", "\n")
	if p.truncated {
		if _, rest, found := strings.Cut(text, "\n"); found {
			text = rest
		}
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	var result []activityEntry
	for _, line := range lines {
		if entry, ok := parseActivityEntry(line); ok {
			result = append(result, entry)
		} else if len(result) > 0 {
			result[len(result)-1].raw += "\r\n" + line
		} else if line != "" && !p.truncated {
			result = append(result, activityEntry{message: line, raw: line})
		}
	}
	slices.Reverse(result)
	return result
}

func parseActivityEntry(line string) (activityEntry, bool) {
	if len(line) < 29 || line[26] != '[' {
		return activityEntry{}, false
	}
	logged, err := time.ParseInLocation("2006-01-02 15:04:05", line[:19], time.Local)
	if err != nil {
		return activityEntry{}, false
	}
	pair, message, ok := strings.Cut(line[27:], "] ")
	// The technical text stays in the log file and the details pane.
	if plain, _, found := strings.Cut(message, " (details: "); found {
		message = plain
	}
	if pair == "" {
		pair = "FolderSync"
	}
	level := strings.TrimSpace(line[20:25])
	switch level {
	case "info":
		level = "Info"
	case "warn":
		level = "Warning"
	case "error":
		level = "Error"
	}
	return activityEntry{clock: logged.Format(core.ClockLayout), level: level, pair: pair, message: message,
		raw: logged.Format("2006-01-02 "+core.ClockLayout) + line[19:]}, ok
}

// cell describes one Activity cell for the ledger: muted time, and the level
// in its status color.
func (p *activityPage) cell(row, col int) ledgerCell {
	if row < 0 || row >= len(p.model.rows) {
		return ledgerCell{}
	}
	e := p.model.rows[row]
	switch col {
	case 0:
		return ledgerCell{text: e.clock, ink: mutedText}
	case 1:
		var ink walk.Color
		switch e.level {
		case "Warning":
			ink = warningInk
		case "Error":
			ink = errorInk
		}
		return ledgerCell{text: e.level, ink: ink}
	case 2:
		return ledgerCell{text: e.pair}
	}
	return ledgerCell{text: e.message}
}
