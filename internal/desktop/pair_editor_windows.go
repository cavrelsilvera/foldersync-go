package desktop

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

var conflictModes = []string{config.ConflictKeepBoth, config.ConflictNewest, config.ConflictLocal, config.ConflictRemote, config.ConflictSkip}
var conflictLabels = []string{"Keep both copies", "Newest wins", "This computer wins", "Server copy wins", "Skip and report"}
var conflictTips = []string{
	"Keep a separate conflict copy when the files differ on both sides.",
	"Use the file with the latest modified date. A tie favors this computer.",
	"Use this computer's file. Move the previous server copy to trash.",
	"Use the server file. Move the previous local copy to trash.",
	"Leave both files in place and report the conflict in Activity.",
}

// One-way modes as the editor offers them. Move is Copy plus the pair's
// move-source option; it is not a mode of its own in the config.
const modeMove = "move"

var modeLabels = map[string]string{
	config.ModeCopy: "Copy", config.ModeUploadOnce: "Copy each version once", modeMove: "Move", config.ModeMirror: "Mirror",
}
var modeTips = map[string]string{
	config.ModeCopy:       "Copies new and changed files. Files that exist only on the destination stay there.",
	config.ModeUploadOnce: "New or changed source files get one delivery. Moving or deleting the delivered copy won't resend it.",
	modeMove:              "Copies each file, checks it arrived, then moves the original to .fsync-trash.",
	config.ModeMirror:     "Matches the source. If a file exists only on the destination, it moves to trash.",
}

// modeKeys lists the one-way modes a direction offers, in menu order.
func modeKeys(direction string) []string {
	if direction == config.DirUpload {
		return []string{config.ModeCopy, config.ModeUploadOnce, modeMove, config.ModeMirror}
	}
	return []string{config.ModeCopy, modeMove, config.ModeMirror}
}

// pairModeKey is the editor's mode for a saved pair.
func pairModeKey(p config.Pair) string {
	if p.MoveSource {
		return modeMove
	}
	return p.OneWayMode
}

const (
	includeHint   = "Empty means every file. Example: *.pdf"
	ignoreHint    = "Ignore wins over Only include. Example: node_modules"
	patternHint   = "A line without / matches the name in any folder. A line with / matches the path from the pair folder. re: starts a regular expression."
	trashNoteText = "Trash stays on the same drive, so it doesn't free space until it's emptied. Tick 'Delete permanently' to free space right away."
)

// Editor colors beyond the general palette.
var (
	stripFill   = walk.RGB(0xF4, 0xF6, 0xF9)
	stripLine   = walk.RGB(0xDD, 0xE2, 0xE8)
	boxLine     = walk.RGB(0xCF, 0xD6, 0xDF)
	panelFill   = walk.RGB(0xF6, 0xF7, 0xF9)
	syncedTint  = walk.RGB(0xE8, 0xF5, 0xEC)
	syncedInk   = walk.RGB(0x1F, 0x7A, 0x4D)
	leftOutTint = walk.RGB(0xF8, 0xEE, 0xF0)
)

type pairEditor struct {
	owner                                    *desktop
	original                                 config.Pair
	dialog                                   *walk.Dialog
	name, local, remote                      *walk.LineEdit
	direction, mode, conflict, connection    *walk.ComboBox
	uploadFiles, downloadFiles               *walk.ComboBox
	transferHint, modeHint                   *walk.Label
	follow, hardLinks, include, monitorLocal *walk.CheckBox
	autoSync, autoDeletes                    *walk.CheckBox
	status                                   *walk.ComboBox
	checkSeconds                             *walk.NumberEdit
	checkLabel                               *walk.Label
	localBrowse, remoteBrowse, save, cancel  *walk.PushButton
	message, summary                         *walk.Label
	includeBox, ignoreBox                    *walk.TextEdit
	includeNote, ignoreNote                  *walk.Label
	subfolders, rootFiles, systemFiles       *walk.CheckBox
	movePanel                                *walk.Composite
	moveOnce, deleteSource, deletePermanent  *walk.CheckBox
	trashNote, conflictLabel, modeLabel      *walk.Label
	trashDays                                *walk.NumberEdit
	route, chips, tryChip                    *walk.CustomWidget
	tryName                                  *walk.LineEdit
	tryText                                  string
	trySynced                                bool
	filterError                              bool
	tabs                                     *walk.TabWidget
	tree                                     folderTree
	treeLocal, treeServer                    bool // the sides the tree lists
	keys                                     []string
	job                                      uiJob
	profiles                                 []core.ConnectionSummary
	fonts                                    struct{ caption, strong, small *walk.Font }
}

func (d *desktop) editPair(pair config.Pair) {
	p := &pairEditor{owner: d, original: pair}
	if err := p.run(); err != nil {
		d.report(err)
	}
	d.refresh()
}

func (p *pairEditor) run() error {
	if err := p.create(); err != nil {
		return err
	}
	defer p.dialog.Dispose()
	placeDialogOnOwnerMonitor(p.dialog, p.owner.window)
	p.dialog.Run()
	return nil
}

// Editor size at 96 DPI; the user's resize is remembered.
const (
	editorWidth  = 900
	editorHeight = 700
)

func (p *pairEditor) create() error {
	title := "Add folder pair"
	if p.original.ID != "" {
		title = "Edit folder pair"
	}
	p.tree.exclude = slices.Clone(p.original.ExcludeFolders)
	p.tree.pair = p.editedPair
	p.tree.changed = p.treeChanged
	dialog := ui.Dialog{
		Title: title, AssignTo: &p.dialog, Font: desktopFont,
		MinSize:       ui.Size{Width: 820, Height: 640},
		Layout:        ui.VBox{MarginsZero: true, Spacing: 0},
		DefaultButton: &p.save, CancelButton: &p.cancel,
		Children: []ui.Widget{
			ui.CustomWidget{AssignTo: &p.route, PaintPixels: releasingMeasure(p.paintRoute), PaintMode: ui.PaintBuffered, InvalidatesOnResize: true,
				MinSize: ui.Size{Height: routeHeight}, MaxSize: ui.Size{Height: routeHeight}},
			ui.Composite{Layout: ui.VBox{Margins: ui.Margins{Left: 16, Top: 12, Right: 16, Bottom: 14}, Spacing: 10}, Children: []ui.Widget{
				ui.TabWidget{AssignTo: &p.tabs, OnCurrentIndexChanged: p.tabChanged,
					Pages: []ui.TabPage{p.foldersPage(), p.syncPage(), p.filtersPage(), p.transferPage()}},
				ui.Label{AssignTo: &p.message, NoPrefix: true, TextColor: errorInk},
				ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 8}, Children: []ui.Widget{
					ui.Label{AssignTo: &p.summary, NoPrefix: true, TextColor: mutedText},
					ui.HSpacer{},
					ui.PushButton{AssignTo: &p.cancel, Text: "Cancel", OnClicked: func() { p.dialog.Cancel() }},
					ui.PushButton{AssignTo: &p.save, Text: "Save pair", OnClicked: p.prepareSave},
				}},
			}},
		},
	}
	if err := dialog.Create(p.owner.window); err != nil {
		return err
	}
	themeForm(p.dialog)
	p.fonts.caption, _ = walk.NewFont(uiFamily, 8, 0)
	p.fonts.small, _ = walk.NewFont(uiFamily, 8, 0)
	p.fonts.strong, _ = walk.NewFont(uiSemibold, 10, strongStyle())
	primaryButton(p.save)
	p.tree.attach()
	p.loadConnections(p.original.ConnectionID, p.original.Protocol())
	p.direction.SetCurrentIndex(max(0, slices.Index(directions, p.original.Direction)))
	p.setModes(pairModeKey(p.original))
	p.conflict.SetCurrentIndex(max(0, slices.Index(conflictModes, p.original.Conflict)))
	// Index 0 is Automatic; index n is n files at a time.
	p.uploadFiles.SetCurrentIndex(min(config.MaxTransferFiles, max(0, p.original.UploadFiles)))
	p.downloadFiles.SetCurrentIndex(min(config.MaxTransferFiles, max(0, p.original.DownloadFiles)))
	p.restoreSize()
	p.updateControls()
	p.loadTree()
	p.checkFilters()
	p.dialog.Closing().Attach(func(canceled *bool, reason walk.CloseReason) {
		*canceled = p.job.active
		if !*canceled {
			p.rememberSize()
		}
	})
	return nil
}

// restoreSize opens the editor at the size the user last gave it.
func (p *pairEditor) restoreSize() {
	size := p.owner.editorSize
	if size.Width < editorWidth || size.Height < editorHeight-60 {
		size = walk.Size{Width: editorWidth, Height: editorHeight}
	}
	p.dialog.SetSize(size)
}

func (p *pairEditor) rememberSize() {
	if size := p.dialog.Size(); size != p.owner.editorSize {
		p.owner.editorSize = size
		if err := p.owner.saveWindowLayout(); err != nil {
			p.owner.app.Log("", "warn", "could not save the pair editor size: "+err.Error())
		}
	}
}

// ---- Folders ----

func (p *pairEditor) foldersPage() ui.TabPage {
	heading := func(text string) ui.Label { return ui.Label{Text: text, Font: sectionFont} }
	return ui.TabPage{Title: "Folders", Layout: ui.VBox{Margins: ui.Margins{Left: 14, Top: 12, Right: 14, Bottom: 12}, Spacing: 10}, Children: []ui.Widget{
		ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 24}, Children: []ui.Widget{
			ui.Composite{Layout: ui.VBox{MarginsZero: true, Spacing: 6}, StretchFactor: 1, Children: []ui.Widget{
				heading("This computer"),
				ui.Composite{Layout: ui.Grid{Columns: 3, MarginsZero: true, Spacing: 8}, Children: []ui.Widget{
					ui.Label{Text: "Pair name", Row: 0},
					ui.LineEdit{AssignTo: &p.name, Text: p.original.Name, Row: 0, Column: 1, ColumnSpan: 2, OnTextChanged: p.invalidateRoute,
						ToolTipText: "Name used in Folder pairs, Transfers, and Activity."},
					ui.Label{Text: "Folder", Row: 1},
					ui.LineEdit{AssignTo: &p.local, Text: p.original.Local, Row: 1, Column: 1, OnTextChanged: p.invalidateRoute, OnEditingFinished: p.loadTree,
						ToolTipText: `Folder on this computer, or a network folder such as \\server\share\folder, to sync with the server folder.`},
					ui.PushButton{AssignTo: &p.localBrowse, Text: "Browse…", Row: 1, Column: 2, OnClicked: p.browseLocal},
				}},
			}},
			ui.Composite{Layout: ui.VBox{MarginsZero: true, Spacing: 6}, StretchFactor: 1, Children: []ui.Widget{
				heading("Server"),
				ui.Composite{Layout: ui.Grid{Columns: 3, MarginsZero: true, Spacing: 8}, Children: []ui.Widget{
					ui.Label{Text: "Connection", Row: 0},
					ui.ComboBox{AssignTo: &p.connection, Row: 0, Column: 1, ColumnSpan: 2, OnCurrentIndexChanged: p.connectionChanged,
						ToolTipText: "Saved server and sign-in details to use for this pair. Add connections on the Connections page."},
					ui.Label{Text: "Folder", Row: 1},
					ui.LineEdit{AssignTo: &p.remote, Text: p.original.Remote, CueBanner: "/share/Folder", Row: 1, Column: 1, OnTextChanged: p.invalidateRoute,
						OnEditingFinished: p.remoteEdited, ToolTipText: "Path on the server to sync with the local folder."},
					ui.PushButton{AssignTo: &p.remoteBrowse, Text: "Browse…", Row: 1, Column: 2, OnClicked: p.browseRemote},
				}},
			}},
		}},
		ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 10}, Children: []ui.Widget{
			ui.CheckBox{AssignTo: &p.subfolders, Text: "Include subfolders", Checked: !p.original.SkipSubfolders, OnCheckedChanged: p.subfoldersChanged,
				ToolTipText: "When off, only files directly in the pair folder sync. Subfolders are left alone on both sides: never copied, changed or deleted."},
			ui.CheckBox{AssignTo: &p.rootFiles, Text: "Include files in the top folder", Checked: !p.original.SkipRootFiles, OnCheckedChanged: p.treeChanged,
				ToolTipText: "When off, files directly in the pair folder are left alone on both sides: never copied, changed, deleted or moved to trash. Ticked subfolders still sync."},
			ui.Label{Text: "Untick a folder below to leave it and everything in it out of the sync.", TextColor: mutedText},
			ui.HSpacer{},
		}},
		p.tree.widget(),
	}}
}

func (p *pairEditor) subfoldersChanged() {
	p.tree.setEnabled(p.subfolders.Checked())
	p.tree.restate()
	p.tree.refresh()
	p.treeChanged()
}

// treeSides is which sides the tree lists for the direction and mode now
// chosen; see core.TreeSides.
func (p *pairEditor) treeSides() (local, server bool) {
	pair := config.Pair{Direction: directions[max(0, p.direction.CurrentIndex())], OneWayMode: p.modeKey()}
	return core.TreeSides(pair)
}

// loadTree lists the sides core.TreeSides names: the source, and the
// destination too when the sync can delete there.
func (p *pairEditor) loadTree() {
	if p.tree.control == nil || p.direction == nil || p.mode == nil {
		return
	}
	local, server := p.treeSides()
	p.treeLocal, p.treeServer = local, server
	p.tree.setEnabled(p.subfolders.Checked())
	localDir := strings.TrimSpace(p.local.Text())
	// The default connections have no ID, so test the selection itself.
	hasServer := p.connection.CurrentIndex() >= 0 && strings.TrimSpace(p.remote.Text()) != ""
	direction, mode := directions[max(0, p.direction.CurrentIndex())], p.modeKey()
	p.tree.sizes = local
	p.tree.source = func(ctx context.Context, pair config.Pair, rel string) ([]core.Subfolder, error) {
		pair.Direction, pair.OneWayMode = direction, mode
		if !hasServer {
			pair.Remote = ""
		}
		return p.owner.app.ListPairSubfolders(ctx, pair, rel)
	}
	root := ""
	switch {
	case local && localDir != "" && server && hasServer:
		root = localDir + " and " + remotePath(p.remote.Text()) // both sides, merged
	case local && localDir != "":
		root = localDir
		if server {
			root += " (choose the server folder to list its subfolders too)"
		}
	case server && hasServer:
		root = remotePath(p.remote.Text())
	}
	p.tree.load(root)
	p.treeChanged()
}

func (p *pairEditor) remoteEdited() {
	if p.treeServer {
		p.loadTree()
	}
}

func (p *pairEditor) connectionChanged() {
	p.updateControls()
	p.invalidateRoute()
	if p.treeServer {
		p.loadTree()
	}
}

// reloadTreeForSides reloads the tree when the direction or mode changes
// the sides it lists.
func (p *pairEditor) reloadTreeForSides() {
	if local, server := p.treeSides(); local != p.treeLocal || server != p.treeServer {
		p.loadTree()
	}
}

// treeChanged follows a tick, a loaded level or a counted size.
func (p *pairEditor) treeChanged() {
	if p.summary != nil {
		p.summary.SetText(p.tree.summary())
	}
	if p.chips != nil {
		p.chips.Invalidate()
		p.updateTry()
	}
}

func (p *pairEditor) tabChanged() {
	if p.tabs == nil {
		return
	}
	if p.tabs.CurrentIndex() == 0 {
		// Patterns edited on Filters change the by-pattern rows.
		p.tree.restate()
		p.tree.refresh()
		p.treeChanged()
	}
}

// editedPair is the pair as the editor shows it now, for the tree and the
// file name check.
func (p *pairEditor) editedPair() config.Pair {
	pair := p.original
	if p.local != nil {
		pair.Local = strings.TrimSpace(p.local.Text())
		pair.Remote = strings.TrimSpace(p.remote.Text())
	}
	if p.includeBox != nil {
		pair.Include, pair.Ignore = config.FilterLines(p.includeBox.Text()), config.FilterLines(p.ignoreBox.Text())
	}
	if p.subfolders != nil {
		pair.SkipSubfolders = !p.subfolders.Checked()
	}
	if p.rootFiles != nil {
		pair.SkipRootFiles = !p.rootFiles.Checked()
	}
	if p.systemFiles != nil {
		pair.SyncTempFiles = !p.systemFiles.Checked()
	}
	if p.connection != nil {
		pair.ConnectionID, pair.Transport = p.selectedConnection(), p.protocol()
	}
	pair.ExcludeFolders = slices.Clone(p.tree.exclude)
	return pair
}

// ---- Route strip ----

const routeHeight = 66

func (p *pairEditor) invalidateRoute() {
	if p.route != nil {
		p.route.Invalidate()
	}
}

func (p *pairEditor) paintRoute(canvas *walk.Canvas, _ walk.Rectangle) error {
	bounds, dpi := p.route.ClientBoundsPixels(), canvas.DPI()
	fillRect(canvas, bounds, stripFill)
	fillRect(canvas, walk.Rectangle{Y: bounds.Height - 1, Width: bounds.Width, Height: 1}, stripLine)
	if p.local == nil || p.fonts.strong == nil {
		return nil
	}
	pad, middle := scalePixels(16, dpi), scalePixels(132, dpi)
	boxW := (bounds.Width - 2*pad - middle) / 2
	boxH := scalePixels(46, dpi)
	y := (bounds.Height - boxH) / 2
	left := walk.Rectangle{X: pad, Y: y, Width: boxW, Height: boxH}
	right := walk.Rectangle{X: bounds.Width - pad - boxW, Y: y, Width: boxW, Height: boxH}
	server := "Server"
	if i := p.connection.CurrentIndex(); i >= 0 && i < len(p.profiles) {
		server = p.profiles[i].Name + " · " + protocolName(p.profiles[i].Protocol)
	}
	localPath, remoteDir := strings.TrimSpace(p.local.Text()), strings.TrimSpace(p.remote.Text())
	if localPath == "" {
		localPath = "Choose a folder"
	}
	if remoteDir == "" {
		remoteDir = "Choose a folder"
	}
	p.paintRouteBox(canvas, left, "This computer", localPath, dpi)
	p.paintRouteBox(canvas, right, server, remoteDir, dpi)
	direction := max(0, p.direction.CurrentIndex())
	mid := walk.Rectangle{X: left.X + left.Width, Y: y, Width: right.X - left.X - left.Width, Height: boxH}
	drawDirection(canvas, walk.Rectangle{X: mid.X, Y: mid.Y, Width: mid.Width, Height: boxH * 3 / 5}, directions[direction], treeBlue, dpi)
	drawText(canvas, directionLabels[direction], p.fonts.caption, mutedText, walk.Rectangle{X: mid.X, Y: mid.Y + boxH*3/5, Width: mid.Width, Height: boxH * 2 / 5}, walk.TextCenter|walk.TextTop)
	return nil
}

func (p *pairEditor) paintRouteBox(canvas *walk.Canvas, box walk.Rectangle, caption, value string, dpi int) {
	fillRect(canvas, box, base100)
	strokeBox(canvas, box, boxLine, dpi)
	pad := scalePixels(10, dpi)
	half := box.Height / 2
	drawText(canvas, caption, p.fonts.caption, mutedText, walk.Rectangle{X: box.X + pad, Y: box.Y + scalePixels(4, dpi), Width: box.Width - 2*pad, Height: half - scalePixels(2, dpi)}, walk.TextBottom)
	drawText(canvas, value, p.fonts.strong, contentInk, walk.Rectangle{X: box.X + pad, Y: box.Y + half, Width: box.Width - 2*pad, Height: half - scalePixels(4, dpi)}, walk.TextTop|walk.TextPathEllipsis)
}

func protocolName(protocol string) string {
	switch protocol {
	case config.ProtocolSFTP:
		return "SFTP"
	case config.ProtocolFTP:
		return "FTP with TLS"
	case config.ProtocolNetwork:
		return "Network folder"
	}
	return "WebDAV"
}

// ---- Sync rules ----

func (p *pairEditor) syncPage() ui.TabPage {
	return ui.TabPage{Title: "Sync rules", Layout: ui.HBox{Margins: ui.Margins{Left: 14, Top: 12, Right: 14, Bottom: 12}, Spacing: 16}, Children: []ui.Widget{
		ui.Composite{Layout: ui.VBox{MarginsZero: true, Spacing: 10}, StretchFactor: 1, Children: []ui.Widget{
			ui.GroupBox{Title: "Sync behavior", Layout: ui.VBox{Spacing: 6}, Children: []ui.Widget{
				ui.Label{Text: "Direction"},
				ui.ComboBox{AssignTo: &p.direction, Model: directionLabels, OnCurrentIndexChanged: p.directionChanged},
				ui.Label{AssignTo: &p.modeLabel, Text: "One-way mode"},
				ui.ComboBox{AssignTo: &p.mode, OnCurrentIndexChanged: p.modeChanged},
				ui.Label{AssignTo: &p.conflictLabel, Text: "When both sides change"},
				ui.ComboBox{AssignTo: &p.conflict, Model: conflictLabels, OnCurrentIndexChanged: p.updateRuleHelp},
				ui.Label{AssignTo: &p.modeHint, NoPrefix: true, TextColor: mutedText},
				pairCheck(&p.deletePermanent, "Delete permanently instead of moving to .fsync-trash", p.original.DeletePermanently,
					"Files this pair removes or replaces are deleted right away and cannot be recovered from .fsync-trash."),
				ui.Composite{AssignTo: &p.movePanel, Visible: false, Layout: ui.VBox{Margins: ui.Margins{Left: 12, Top: 2}, Spacing: 6}, Children: []ui.Widget{
					pairCheck(&p.moveOnce, "Only once per file version", p.original.MoveSource && p.original.OneWayMode == config.ModeUploadOnce,
						"Like Copy each version once: a moved file that comes back unchanged is not sent again."),
					ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 6}, Children: []ui.Widget{
						ui.Label{Text: "Empty .fsync-trash after"},
						ui.NumberEdit{AssignTo: &p.trashDays, MinValue: 0, MaxValue: config.MaxTrashDays, Decimals: 0, Value: float64(p.original.TrashDays),
							Suffix: " days", MinSize: ui.Size{Width: 90},
							ToolTipText: "Each sync removes this pair's trash run folders older than this, on this computer and on the server. 0 keeps them."},
						ui.HSpacer{},
					}},
					ui.CheckBox{AssignTo: &p.deleteSource, Text: "Delete permanently instead of moving to trash", Checked: p.original.DeleteSourcePermanently,
						Alignment: ui.AlignHNearVCenter, OnCheckedChanged: p.updateMove,
						ToolTipText: "The original is deleted and cannot be recovered from .fsync-trash."},
					ui.Label{AssignTo: &p.trashNote, Text: trashNoteText, TextColor: mutedText, NoPrefix: true},
				}},
			}},
			ui.VSpacer{},
		}},
		ui.Composite{Layout: ui.VBox{MarginsZero: true, Spacing: 10}, StretchFactor: 1, Children: []ui.Widget{
			pairOptionsGroup("Automatic sync",
				ui.CheckBox{AssignTo: &p.autoSync, Text: "Automatically sync while FolderSync is open", Alignment: ui.AlignHNearVCenter,
					Checked: p.original.AutoSync, OnCheckedChanged: p.updateControls, ToolTipText: "Start syncing when FolderSync opens, sync local changes a few seconds after they settle, and check the server on the interval below."},
				ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 6}, Children: []ui.Widget{
					ui.Label{AssignTo: &p.checkLabel, Text: "Check the server every"},
					ui.NumberEdit{AssignTo: &p.checkSeconds, MinValue: config.MinCheckSeconds, MaxValue: config.MaxCheckSeconds, Decimals: 0,
						Value: float64(config.ClampCheckSeconds(p.original.CheckSeconds)), Suffix: " seconds", MinSize: ui.Size{Width: 110},
						ToolTipText: "How often automatic sync looks for changes on the server, from 15 to 3600 seconds. Shorter intervals mean more connections to the server."},
					ui.HSpacer{},
				}},
				pairCheck(&p.autoDeletes, "Apply deletions during automatic sync", p.original.AutoDeletes, "Automatically apply removed files in two-way or mirror mode. Leave this off to defer those deletions until a manual sync."),
			),
			pairOptionsGroup("Manual sync and change notices",
				pairCheck(&p.include, "Include this pair in Sync all", !p.original.Paused, "Include this pair when you click Sync all. Sync selected and automatic sync work independently."),
				pairCheck(&p.monitorLocal, "Monitor local folder changes while FolderSync is open", p.original.MonitorLocal, "Show a notice when local files change. The notice itself does not start a sync."),
			),
			pairOptionsGroup("Status",
				ui.ComboBox{AssignTo: &p.status, Model: []string{"Active", "Inactive"}, CurrentIndex: statusIndex(p.original.Disabled),
					ToolTipText: "Inactive stops all syncing and folder monitoring for this pair until you set it to Active again."},
			),
			ui.VSpacer{},
		}},
	}}
}

// setModes fills the mode menu for the direction and selects key, or Copy
// when the direction does not offer it.
func (p *pairEditor) setModes(key string) {
	direction := directions[max(0, p.direction.CurrentIndex())]
	p.keys = modeKeys(direction)
	labels := make([]string, len(p.keys))
	for i, k := range p.keys {
		labels[i] = modeLabels[k]
	}
	p.mode.SetModel(labels)
	p.mode.SetCurrentIndex(max(0, slices.Index(p.keys, key)))
}

func (p *pairEditor) modeKey() string {
	if i := p.mode.CurrentIndex(); i >= 0 && i < len(p.keys) {
		return p.keys[i]
	}
	return config.ModeCopy
}

func (p *pairEditor) directionChanged() {
	if p.mode == nil {
		return
	}
	p.setModes(p.modeKey())
	p.updateControls()
	p.invalidateRoute()
	p.reloadTreeForSides()
}

// modeChanged explains Move once, the first time a pair is set to it.
func (p *pairEditor) modeChanged() {
	if p.modeKey() == modeMove && !p.original.MoveSource && p.dialog != nil && p.dialog.Visible() {
		side := "this computer"
		if p.direction.CurrentIndex() == 1 {
			side = "the server"
		}
		if !confirm(p.dialog, "Move files?",
			"Each file this pair sends from now on is removed from "+side+" once its copy is checked on the other side. "+
				"It goes to the .fsync-trash folder there unless you also choose to delete permanently.\r\n\r\n"+
				"Files that are already on both sides, files that fail, and files that change during the transfer stay where they are.") {
			p.mode.SetCurrentIndex(0)
			return
		}
		if p.trashDays.Value() == 0 {
			p.trashDays.SetValue(config.DefaultTrashDays)
		}
	}
	p.updateRuleHelp()
	p.reloadTreeForSides()
}

func (p *pairEditor) updateMove() {
	if p.movePanel == nil || p.trashNote == nil {
		return
	}
	move := p.direction.CurrentIndex() != 2 && p.modeKey() == modeMove
	p.movePanel.SetVisible(move)
	p.moveOnce.SetVisible(p.direction.CurrentIndex() == 0)
	p.trashNote.SetVisible(!p.deleteSource.Checked())
	p.deletePermanent.SetVisible(!move)
}

func (p *pairEditor) updateRuleHelp() {
	if p.modeHint == nil || p.autoDeletes == nil || p.mode == nil {
		return
	}
	direction := max(0, p.direction.CurrentIndex())
	p.direction.SetToolTipText([]string{
		"Send files from this computer to the server. Changes on the server do not change local files.",
		"Get files from the server. Changes on this computer do not change remote files.",
		"Send and receive changes between this computer and the server.",
	}[direction])
	tip := modeTips[p.modeKey()]
	p.mode.SetToolTipText(tip)
	conflict := max(0, p.conflict.CurrentIndex())
	p.conflict.SetToolTipText(conflictTips[conflict])
	twoWay := direction == 2
	p.modeLabel.SetVisible(!twoWay)
	p.mode.SetVisible(!twoWay)
	p.conflictLabel.SetVisible(twoWay)
	p.conflict.SetVisible(twoWay)
	if twoWay {
		tip = conflictTips[conflict]
	}
	p.modeHint.SetText(tip)
	p.updateMove()
}

// ---- Filters ----

func (p *pairEditor) filtersPage() ui.TabPage {
	box := func(target **walk.TextEdit, lines []string, tip string) ui.TextEdit {
		return ui.TextEdit{AssignTo: target, Text: strings.Join(lines, "\r\n"), VScroll: true, Font: ui.Font{Family: "Consolas", PointSize: 10},
			MinSize: ui.Size{Height: 120}, MaxSize: ui.Size{Height: 120}, ToolTipText: tip, OnTextChanged: p.checkFilters}
	}
	column := func(title string, target **walk.TextEdit, lines []string, note **walk.Label, hint, tip string) ui.Composite {
		return ui.Composite{Layout: ui.VBox{MarginsZero: true, Spacing: 4}, StretchFactor: 1, Children: []ui.Widget{
			ui.Label{Text: title, Font: sectionFont},
			box(target, lines, tip),
			ui.Label{AssignTo: note, Text: hint, NoPrefix: true, TextColor: mutedText},
		}}
	}
	panel := func(children ...ui.Widget) ui.Composite {
		return ui.Composite{Background: ui.SolidColorBrush{Color: panelFill}, Layout: ui.VBox{Margins: ui.Margins{Left: 12, Top: 8, Right: 12, Bottom: 8}, Spacing: 4}, Children: children}
	}
	return ui.TabPage{Title: "Filters", Layout: ui.VBox{Margins: ui.Margins{Left: 14, Top: 12, Right: 14, Bottom: 12}, Spacing: 10}, Children: []ui.Widget{
		ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 16}, Children: []ui.Widget{
			column("Only include", &p.includeBox, p.original.Include, &p.includeNote, includeHint, "Sync only files that match one of these lines. Folders are still searched."),
			column("Ignore", &p.ignoreBox, p.original.Ignore, &p.ignoreNote, ignoreHint, "Never sync files or folders that match one of these lines. FolderSync leaves them alone on both sides."),
		}},
		panel(
			ui.Label{Text: "Folders left out in the Folders tab", Font: primaryFont},
			ui.CustomWidget{AssignTo: &p.chips, PaintPixels: releasingMeasure(p.paintChips), PaintMode: ui.PaintBuffered, InvalidatesOnResize: true,
				MinSize: ui.Size{Height: 26}, MaxSize: ui.Size{Height: 26}},
			ui.Label{Text: "Change these by ticking folders on the Folders tab.", TextColor: mutedText},
		),
		panel(
			ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 8}, Children: []ui.Widget{
				ui.CheckBox{AssignTo: &p.systemFiles, Text: "Skip temporary files", Checked: !p.original.SyncTempFiles, OnCheckedChanged: p.updateTry,
					ToolTipText: "Leave these files alone on both sides: never copied or deleted. Activity notes what was skipped."},
				ui.Label{Text: strings.Join(config.TempPatterns, ", "), TextColor: mutedText},
				ui.HSpacer{},
			}},
			ui.Label{Text: "Always skipped: " + alwaysSkipped(), TextColor: mutedText, NoPrefix: true},
		),
		ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 8}, Children: []ui.Widget{
			ui.Label{Text: "Try a file name"},
			ui.LineEdit{AssignTo: &p.tryName, CueBanner: "Reports/2024/summary.pdf", MinSize: ui.Size{Width: 260}, OnTextChanged: p.updateTry},
			ui.CustomWidget{AssignTo: &p.tryChip, PaintPixels: releasingMeasure(p.paintTry), PaintMode: ui.PaintBuffered, InvalidatesOnResize: true,
				MinSize: ui.Size{Height: 24, Width: 280}, MaxSize: ui.Size{Height: 24}},
			ui.HSpacer{},
		}},
		ui.Label{Text: patternHint, NoPrefix: true, TextColor: mutedText},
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
	p.updateTry()
}

// updateTry runs the real matcher on the name in the Try box.
func (p *pairEditor) updateTry() {
	if p.tryName == nil || p.tryChip == nil {
		return
	}
	name := strings.TrimSpace(p.tryName.Text())
	p.tryText, p.trySynced = "", false
	if name != "" {
		why, err := core.WhyLeftOut(p.editedPair(), name)
		switch {
		case err != nil:
			p.tryText = "Fix the pattern error above first"
		case why == "":
			p.tryText, p.trySynced = "Synced", true
		default:
			p.tryText = "Left out: " + why
		}
	}
	p.tryChip.Invalidate()
}

func (p *pairEditor) paintTry(canvas *walk.Canvas, _ walk.Rectangle) error {
	bounds, dpi := p.tryChip.ClientBoundsPixels(), canvas.DPI()
	fillRect(canvas, bounds, base100)
	if p.tryText == "" || p.fonts.small == nil {
		return nil
	}
	fill, ink := leftOutTint, excludedInk
	if p.trySynced {
		fill, ink = syncedTint, syncedInk
	}
	pad := scalePixels(8, dpi)
	w := min(bounds.Width, textWidth(canvas, p.tryText, p.tree.fonts.body)+2*pad)
	chip := walk.Rectangle{Width: w, Height: bounds.Height}
	fillRect(canvas, chip, fill)
	drawText(canvas, p.tryText, p.tree.fonts.body, ink, walk.Rectangle{X: pad, Width: w - 2*pad, Height: bounds.Height}, walk.TextVCenter)
	return nil
}

// paintChips shows the excluded folders as small outlined labels.
func (p *pairEditor) paintChips(canvas *walk.Canvas, _ walk.Rectangle) error {
	bounds, dpi := p.chips.ClientBoundsPixels(), canvas.DPI()
	fillRect(canvas, bounds, panelFill)
	font := p.tree.fonts.small
	if font == nil {
		return nil
	}
	if len(p.tree.exclude) == 0 {
		drawText(canvas, "None. Every subfolder syncs.", p.tree.fonts.body, mutedText, bounds, walk.TextVCenter)
		return nil
	}
	x, gap, pad, h := 0, scalePixels(6, dpi), scalePixels(6, dpi), scalePixels(20, dpi)
	for i, folder := range p.tree.exclude {
		text := folder
		w := textWidth(canvas, text, font) + 2*pad
		if x+w > bounds.Width {
			more := "+" + strconv.Itoa(len(p.tree.exclude)-i) + " more"
			drawText(canvas, more, font, mutedText, walk.Rectangle{X: x, Width: bounds.Width - x, Height: bounds.Height}, walk.TextVCenter)
			break
		}
		chip := walk.Rectangle{X: x, Y: (bounds.Height - h) / 2, Width: w, Height: h}
		fillRect(canvas, chip, base100)
		strokeBox(canvas, chip, excludedInk, dpi)
		drawText(canvas, text, font, excludedInk, walk.Rectangle{X: x + pad, Y: chip.Y, Width: w - 2*pad, Height: h}, walk.TextVCenter)
		x += w + gap
	}
	return nil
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
	return strings.Join(names, ", ")
}

// ---- Transfers ----

func (p *pairEditor) transferPage() ui.TabPage {
	return ui.TabPage{Title: "Transfers", Layout: ui.HBox{Margins: ui.Margins{Left: 14, Top: 12, Right: 14, Bottom: 12}, Spacing: 16}, Children: []ui.Widget{
		ui.Composite{Layout: ui.VBox{MarginsZero: true, Spacing: 10}, StretchFactor: 1, MinSize: ui.Size{Width: 460}, Children: []ui.Widget{
			ui.GroupBox{Title: "Files at a time (SFTP and FTP)", Layout: ui.Grid{Columns: 2, Spacing: 8}, Children: []ui.Widget{
				ui.Label{Text: "Simultaneous uploads", Row: 0},
				ui.ComboBox{AssignTo: &p.uploadFiles, Model: transferChoices(), Row: 0, Column: 1, ToolTipText: "Automatic sends small files several at once and measures whether a second large file raises the total speed. A number fixes how many files upload at once."},
				ui.Label{Text: "Simultaneous downloads", Row: 1},
				ui.ComboBox{AssignTo: &p.downloadFiles, Model: transferChoices(), Row: 1, Column: 1,
					ToolTipText: "Automatic measures what the connection gains from one more file. A number fixes how many files download at once. Downloads that share a linked destination run one at a time."},
				ui.Label{AssignTo: &p.transferHint, NoPrefix: true, TextColor: mutedText, Row: 2, ColumnSpan: 2},
			}},
			ui.VSpacer{},
		}},
		ui.Composite{Layout: ui.VBox{MarginsZero: true, Spacing: 10}, StretchFactor: 1, Children: []ui.Widget{
			pairOptionsGroup("File links",
				pairCheck(&p.follow, "Follow symbolic links and junctions", p.original.FollowLinks, "Sync the targets of local links and junctions. A target can be outside the selected folder."),
				pairCheck(&p.hardLinks, "Keep hard links intact (write downloads in place)", p.original.PreserveHardlinks, "Write downloaded content to the existing file so every hard link continues to point to it."),
			),
			ui.VSpacer{},
		}},
	}}
}

func pairOptionsGroup(title string, options ...ui.Widget) ui.GroupBox {
	return ui.GroupBox{Title: title, Layout: ui.HBox{Spacing: 8}, Children: []ui.Widget{
		ui.Composite{Layout: ui.VBox{MarginsZero: true, Spacing: 5}, Children: options},
		ui.HSpacer{},
	}}
}

// mirrorWarning is the question asked when a pair switches to mirror mode.
func mirrorWarning(permanent bool) string {
	if permanent {
		return "Mirror mode permanently deletes files on the destination when the source does not have them. They do not go to .fsync-trash."
	}
	return "Mirror mode moves files to trash on the destination when the source does not have them."
}

func pairCheck(target **walk.CheckBox, text string, checked bool, tip string) ui.CheckBox {
	return ui.CheckBox{AssignTo: target, Text: text, Checked: checked, Alignment: ui.AlignHNearVCenter, ToolTipText: tip}
}

func transferChoices() []string {
	values := []string{"Automatic"}
	for i := range config.MaxTransferFiles {
		values = append(values, strconv.Itoa(i+1))
	}
	return values
}

// ---- State ----

func (p *pairEditor) updateControls() {
	if p.save == nil || p.transferHint == nil || p.mode == nil {
		return
	}
	idle := !p.job.active
	for _, control := range []walk.Widget{p.name, p.local, p.remote, p.localBrowse, p.connection, p.direction, p.follow, p.hardLinks, p.include, p.subfolders, p.rootFiles, p.systemFiles, p.monitorLocal, p.autoSync, p.cancel} {
		control.SetEnabled(idle)
	}
	p.includeBox.SetEnabled(idle)
	p.ignoreBox.SetEnabled(idle)
	p.save.SetEnabled(idle && !p.filterError)
	p.remoteBrowse.SetEnabled(idle && len(p.profiles) > 0)
	twoWay := p.direction.CurrentIndex() == 2
	p.mode.SetEnabled(idle && !twoWay)
	p.conflict.SetEnabled(idle && twoWay)
	p.autoDeletes.SetEnabled(idle && p.autoSync.Checked())
	p.checkSeconds.SetEnabled(idle && p.autoSync.Checked())
	p.checkLabel.SetEnabled(idle && p.autoSync.Checked())
	p.updateRuleHelp()
	limits := p.protocol() != config.ProtocolWebDAV
	p.uploadFiles.SetEnabled(idle && limits && p.direction.CurrentIndex() != 1)
	p.downloadFiles.SetEnabled(idle && limits && p.direction.CurrentIndex() != 0)
	hint := ""
	switch {
	case !limits:
		hint = "WebDAV transfers one file at a time. To set limits, choose an SFTP, FTP or network folder connection on the Folders tab."
	case p.direction.CurrentIndex() == 0:
		hint = "This pair is set to Upload only. The download limit is disabled."
	case p.direction.CurrentIndex() == 1:
		hint = "This pair is set to Download only. The upload limit is disabled."
	}
	p.transferHint.SetText(hint)
	p.transferHint.SetVisible(hint != "")
}

func (p *pairEditor) prepareSave() {
	if p.job.active {
		return
	}
	pair := p.original
	pair.Name, pair.Local, pair.Remote = strings.TrimSpace(p.name.Text()), strings.TrimSpace(p.local.Text()), strings.TrimSpace(p.remote.Text())
	if len(p.profiles) == 0 {
		p.message.SetText("Add a connection on the Connections page first.")
		return
	}
	pair.Transport = p.protocol()
	if pair.Protocol() != config.ProtocolWebDAV {
		pair.UploadFiles = max(0, p.uploadFiles.CurrentIndex())
		pair.DownloadFiles = max(0, p.downloadFiles.CurrentIndex())
	}
	pair.ConnectionID = p.selectedConnection()
	pair.Direction = directions[max(0, p.direction.CurrentIndex())]
	key := p.modeKey()
	pair.OneWayMode, pair.MoveSource = key, false
	if key == modeMove {
		pair.OneWayMode, pair.MoveSource = config.ModeCopy, true
		if pair.Direction == config.DirUpload && p.moveOnce.Checked() {
			pair.OneWayMode = config.ModeUploadOnce
		}
	}
	if pair.Direction == config.DirTwoWay {
		pair.OneWayMode, pair.MoveSource = p.original.OneWayMode, false
		if pair.OneWayMode == config.ModeUploadOnce || pair.OneWayMode == "" {
			pair.OneWayMode = config.ModeCopy
		}
	}
	pair.DeleteSourcePermanently = pair.MoveSource && p.deleteSource.Checked()
	pair.DeletePermanently = p.deletePermanent.Checked()
	if pair.MoveSource {
		pair.DeletePermanently = pair.DeleteSourcePermanently
	}
	pair.TrashDays = int(p.trashDays.Value())
	pair.Conflict = conflictModes[max(0, p.conflict.CurrentIndex())]
	pair.FollowLinks, pair.PreserveHardlinks, pair.Paused = p.follow.Checked(), p.hardLinks.Checked(), !p.include.Checked()
	pair.MonitorLocal = p.monitorLocal.Checked()
	pair.AutoSync = p.autoSync.Checked()
	pair.AutoDeletes = pair.AutoSync && p.autoDeletes.Checked()
	pair.CheckSeconds = config.ClampCheckSeconds(int(p.checkSeconds.Value()))
	pair.Disabled = p.status.CurrentIndex() == 1
	pair.Include, pair.Ignore = config.FilterLines(p.includeBox.Text()), config.FilterLines(p.ignoreBox.Text())
	pair.SkipSubfolders = !p.subfolders.Checked()
	pair.SkipRootFiles = !p.rootFiles.Checked()
	pair.SyncTempFiles = !p.systemFiles.Checked()
	pair.ExcludeFolders = slices.Clone(p.tree.exclude)
	if pair.Disabled && !p.original.Disabled && p.owner.busy(pair.ID) && !confirmDisable(p.dialog, pair.Name) {
		return
	}
	if err := pair.Normalize(); err != nil {
		p.message.SetText(err.Error())
		return
	}
	if !p.localReady(pair.Local) {
		return
	}
	if pair.Direction != config.DirTwoWay && pair.OneWayMode == config.ModeMirror &&
		(p.original.OneWayMode != config.ModeMirror || p.original.Direction != pair.Direction) &&
		!confirm(p.dialog, "Use mirror mode?", mirrorWarning(pair.DeletePermanently)) {
		return
	}
	if p.original.ID == "" || p.original.Local == pair.Local && p.original.Remote == pair.Remote && p.original.Protocol() == pair.Protocol() && p.original.ConnectionID == pair.ConnectionID {
		p.savePair(pair, "")
		return
	}
	p.message.SetText("Checking the new folder locations…")
	p.job.start(p.dialog, func() func() {
		preview, err := p.owner.app.PreviewChange(context.Background(), pair)
		return func() {
			p.updateControls()
			p.message.SetText("")
			if err != nil {
				p.message.SetText(plainError(err, core.Where{Remote: pair.Remote, Local: pair.Local}))
				return
			}
			choice, err := chooseLocationChange(p.dialog, preview)
			if err != nil {
				p.message.SetText(err.Error())
			} else if choice != "" {
				p.savePair(pair, choice)
			}
		}
	})
	p.updateControls()
}

func (p *pairEditor) savePair(pair config.Pair, choice string) {
	p.message.SetText("Saving folder pair…")
	if choice == core.ChangeMove {
		p.message.SetText("Moving the folder and saving the pair…")
	}
	if choice == core.ChangeKeepWebDAVDates {
		p.message.SetText("Comparing remote files and restoring saved dates…")
	}
	p.job.start(p.dialog, func() func() {
		_, err := p.owner.app.SavePairWith(context.Background(), pair, choice)
		return func() {
			p.updateControls()
			if err != nil {
				p.message.SetText(plainError(err, core.Where{Remote: pair.Remote, Local: pair.Local}))
			} else {
				p.dialog.Accept()
			}
		}
	})
	p.updateControls()
}

func (p *pairEditor) browseLocal() {
	dialog := walk.FileDialog{Title: "Choose a local folder"}
	if ok, err := dialog.ShowBrowseFolder(p.dialog); err != nil {
		p.message.SetText(err.Error())
	} else if ok {
		p.local.SetText(dialog.FilePath)
		p.loadTree()
	}
}

// loadConnections lists every saved connection, with its protocol in the
// name, and selects id, or the first one of the protocol.
func (p *pairEditor) loadConnections(id, protocol string) {
	if p.connection == nil {
		return
	}
	p.profiles = nil
	var names []string
	for _, c := range p.owner.app.ConnectionSummaries() {
		if c.Address != "" {
			p.profiles = append(p.profiles, c)
			names = append(names, c.Label()+" · "+protocolName(c.Protocol))
		}
	}
	p.connection.SetModel(names)
	if len(names) == 0 {
		return
	}
	i := slices.IndexFunc(p.profiles, func(c core.ConnectionSummary) bool { return c.ID == id && c.Protocol == protocol })
	if i < 0 {
		i = slices.IndexFunc(p.profiles, func(c core.ConnectionSummary) bool { return c.Protocol == protocol })
	}
	p.connection.SetCurrentIndex(max(0, i))
}

// selectProtocol picks the first connection of a protocol.
func (p *pairEditor) selectProtocol(protocol string) {
	if i := slices.IndexFunc(p.profiles, func(c core.ConnectionSummary) bool { return c.Protocol == protocol }); i >= 0 {
		p.connection.SetCurrentIndex(i)
	}
}

func (p *pairEditor) selectedConnection() string {
	i := p.connection.CurrentIndex()
	if i >= 0 && i < len(p.profiles) {
		return p.profiles[i].ID
	}
	return ""
}

func (p *pairEditor) protocol() string {
	i := p.connection.CurrentIndex()
	if i >= 0 && i < len(p.profiles) {
		return p.profiles[i].Protocol
	}
	return config.ProtocolWebDAV
}

func (p *pairEditor) browseRemote() {
	browser := remoteBrowser{app: p.owner.app, protocol: p.protocol(), connectionID: p.selectedConnection()}
	folder, err := browser.run(p.dialog, p.remote.Text())
	if err != nil {
		p.message.SetText(err.Error())
	} else if folder != "" {
		p.remote.SetText(folder)
		p.remoteEdited()
	}
}

// localReady offers to create a local folder that does not exist yet. Only
// the typed folder is created, with its missing parents.
func (p *pairEditor) localReady(dir string) bool {
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		return true // other problems are reported when the pair is saved
	}
	if !confirm(p.dialog, "Create the local folder?", dir+" doesn't exist. Create it?") {
		return false
	}
	if err := core.CreateLocalFolder(dir); err != nil {
		p.message.SetText(plainError(err, core.Where{Local: dir}))
		return false
	}
	return true
}
