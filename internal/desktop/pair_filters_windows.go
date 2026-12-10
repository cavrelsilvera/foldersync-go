package desktop

import (
	"strings"

	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

const (
	includeHint = "One pattern per line. Empty means every file. Example: *.pdf or reports/**/*.xlsx"
	ignoreHint  = "One pattern per line. Ignore wins over Only include. Example: *.tmp, node_modules or re:\\.bak$"
)

// filtersPage holds the pair's Only include and Ignore lists. A plain line
// is a wildcard (* ? ** [abc]); a line starting with re: is a regular expression.
func (p *pairEditor) filtersPage() ui.TabPage {
	box := func(target **walk.TextEdit, lines []string, tip string) ui.TextEdit {
		return ui.TextEdit{AssignTo: target, Text: strings.Join(lines, "\r\n"), VScroll: true, Font: ui.Font{Family: "Consolas", PointSize: 10},
			MinSize: ui.Size{Height: 96}, ToolTipText: tip, OnTextChanged: p.checkFilters}
	}
	return ui.TabPage{Title: "Filters", Layout: ui.VBox{Spacing: 10}, Children: []ui.Widget{
		pairCheck(&p.systemFiles, "Skip temporary files ("+strings.Join(config.TempPatterns, ", ")+")", !p.original.SyncTempFiles,
			"Leave these files alone on both sides: never copied or deleted. Activity notes what was skipped."),
		ui.Label{Text: "Always skipped: " + alwaysSkipped(), TextColor: mutedText, NoPrefix: true},
		pairCheck(&p.subfolders, "Include subfolders", !p.original.SkipSubfolders,
			"When off, only files directly in the pair folder sync. Subfolders are left alone on both sides: never copied, changed or deleted."),
		ui.GroupBox{Title: "Only include", Layout: ui.VBox{Spacing: 4}, Children: []ui.Widget{
			box(&p.includeBox, p.original.Include, "Sync only files that match one of these lines. Folders are still searched."),
			ui.Label{AssignTo: &p.includeNote, Text: includeHint, NoPrefix: true},
		}},
		ui.GroupBox{Title: "Ignore", Layout: ui.VBox{Spacing: 4}, Children: []ui.Widget{
			box(&p.ignoreBox, p.original.Ignore, "Never sync files or folders that match one of these lines. FolderSync leaves them alone on both sides."),
			ui.Label{AssignTo: &p.ignoreNote, Text: ignoreHint, NoPrefix: true},
		}},
		ui.Label{Text: "A line without / matches the name in any folder. A line with / matches the path from the pair folder. re: starts a regular expression.", NoPrefix: true},
		ui.VSpacer{},
	}}
}

// checkFilters shows the first bad line under its box and blocks Save until it is fixed.
func (p *pairEditor) checkFilters() {
	if p.includeBox == nil || p.ignoreBox == nil || p.includeNote == nil || p.ignoreNote == nil {
		return
	}
	bad := false
	for _, f := range []struct {
		box  *walk.TextEdit
		note *walk.Label
		hint string
	}{{p.includeBox, p.includeNote, includeHint}, {p.ignoreBox, p.ignoreNote, ignoreHint}} {
		text, color := f.hint, mutedText
		for _, line := range config.FilterLines(f.box.Text()) {
			if _, err := config.CompilePattern(line); err != nil {
				text, color, bad = err.Error(), errorInk, true
				break
			}
		}
		f.note.SetText(text)
		f.note.SetTextColor(color)
	}
	if bad != p.filterError {
		p.filterError = bad
		p.updateControls()
	}
}

// alwaysSkipped lists the names no setting syncs, without the app's own
// .fsync-* files.
func alwaysSkipped() string {
	var names []string
	for _, name := range core.IgnoredNames() {
		if name != ".fsync-*" {
			names = append(names, name)
		}
	}
	// Two lines, so the dialog keeps its width.
	half := (len(names) + 1) / 2
	return strings.Join(names[:half], ", ") + ",\r\n" + strings.Join(names[half:], ", ")
}
