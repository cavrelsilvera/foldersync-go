package desktop

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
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
var oneWayModes = []string{config.ModeCopy, config.ModeMirror, config.ModeUploadOnce}
var oneWayLabels = []string{"Copy and keep destination files", "Mirror source to destination", "Upload each file version once"}
var oneWayTips = []string{
	"Copy new and changed files. Files that exist only on the destination stay there.",
	"Match the source. If a file exists only on the destination, move it to trash.",
	"New or changed source files get one delivery. Moving or deleting the delivered copy won't resend it.",
}

type pairEditor struct {
	owner                                                           *desktop
	original                                                        config.Pair
	dialog                                                          *walk.Dialog
	name, local, remote                                             *walk.LineEdit
	direction, mode, conflict, transport, connection                *walk.ComboBox
	uploadFiles, downloadFiles                                      *walk.ComboBox
	transferHint                                                    *walk.Label
	modeHint                                                        *walk.Label
	follow, hardLinks, include, monitorLocal, autoSync, autoDeletes *walk.CheckBox
	status                                                          *walk.ComboBox
	checkSeconds                                                    *walk.NumberEdit
	checkLabel                                                      *walk.Label
	localBrowse, remoteBrowse, save, cancel                         *walk.PushButton
	message                                                         *walk.Label
	includeBox, ignoreBox                                           *walk.TextEdit
	subfolders                                                      *walk.CheckBox
	systemFiles                                                     *walk.CheckBox
	moveSource, deleteSource                                        *walk.CheckBox
	moveSourceNote                                                  *walk.Label
	trashNote                                                       *walk.Label
	trashDays                                                       *walk.NumberEdit
	includeNote, ignoreNote                                         *walk.Label
	filterError                                                     bool
	tabs                                                            *walk.TabWidget
	job                                                             uiJob
	profiles                                                        []core.ConnectionSummary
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

func (p *pairEditor) create() error {
	title := "Add folder pair"
	if p.original.ID != "" {
		title = "Edit folder pair"
	}
	dialog := ui.Dialog{
		Title: title, AssignTo: &p.dialog, Font: desktopFont,
		MinSize:       ui.Size{Width: 680, Height: 550},
		Layout:        ui.VBox{Margins: ui.Margins{Left: 16, Top: 14, Right: 16, Bottom: 14}, Spacing: 10},
		DefaultButton: &p.save, CancelButton: &p.cancel,
		Children: []ui.Widget{
			ui.TabWidget{AssignTo: &p.tabs, Pages: []ui.TabPage{p.foldersPage(), p.syncPage(), p.filtersPage(), p.transferPage()}},
			ui.Label{AssignTo: &p.message, NoPrefix: true},
			ui.Composite{Layout: ui.HBox{MarginsZero: true}, Children: []ui.Widget{
				ui.HSpacer{},
				ui.PushButton{AssignTo: &p.cancel, Text: "Cancel", OnClicked: func() { p.dialog.Cancel() }},
				ui.PushButton{AssignTo: &p.save, Text: "Save pair", OnClicked: p.prepareSave},
			}},
		},
	}
	if err := dialog.Create(p.owner.window); err != nil {
		return err
	}
	p.transport.SetCurrentIndex(0)
	if p.original.Protocol() == config.ProtocolSFTP || p.original.ID == "" && !p.hasConnection(config.ProtocolWebDAV) && p.hasConnection(config.ProtocolSFTP) {
		p.transport.SetCurrentIndex(1)
	} else if p.original.Protocol() == config.ProtocolFTP || p.original.ID == "" && !p.hasConnection(config.ProtocolWebDAV) && p.hasConnection(config.ProtocolFTP) {
		p.transport.SetCurrentIndex(2)
	}
	p.loadConnections(p.original.ConnectionID)
	p.showTrashSize()
	p.direction.SetCurrentIndex(max(0, slices.Index(directions, p.original.Direction)))
	p.mode.SetCurrentIndex(max(0, slices.Index(oneWayModes, p.original.OneWayMode)))
	p.conflict.SetCurrentIndex(max(0, slices.Index(conflictModes, p.original.Conflict)))
	// Index 0 is Automatic; index n is n files at a time.
	p.uploadFiles.SetCurrentIndex(min(config.MaxTransferFiles, max(0, p.original.UploadFiles)))
	p.downloadFiles.SetCurrentIndex(min(config.MaxTransferFiles, max(0, p.original.DownloadFiles)))
	p.updateControls()
	p.dialog.Closing().Attach(func(canceled *bool, reason walk.CloseReason) { *canceled = p.job.active })
	return nil
}

func (p *pairEditor) foldersPage() ui.TabPage {
	return ui.TabPage{Title: "Folders", Layout: ui.VBox{Spacing: 12}, Children: []ui.Widget{
		ui.Composite{Layout: ui.Grid{Columns: 3, Spacing: 8, MarginsZero: true}, Children: []ui.Widget{
			ui.Label{Text: "Pair name", Row: 0},
			ui.LineEdit{AssignTo: &p.name, Text: p.original.Name, Row: 0, Column: 1, ColumnSpan: 2, ToolTipText: "Name used in Folder pairs, Transfers, and Activity."},
			ui.Label{Text: "Local folder", Row: 1},
			ui.LineEdit{AssignTo: &p.local, Text: p.original.Local, Row: 1, Column: 1, ToolTipText: `Folder on this computer, or a network folder such as \\server\share\folder, to sync with the remote folder.`},
			ui.PushButton{AssignTo: &p.localBrowse, Text: "Browse…", Row: 1, Column: 2, OnClicked: p.browseLocal},
		}},
		ui.GroupBox{Title: "Remote server", Layout: ui.Grid{Columns: 3, Spacing: 8}, Children: []ui.Widget{
			ui.Label{Text: "Protocol", Row: 0},
			ui.ComboBox{AssignTo: &p.transport, Model: []string{"WebDAV over HTTPS", "SFTP", "FTP with TLS"}, ToolTipText: "Choose the file transfer protocol supported by your server.", Row: 0, Column: 1, ColumnSpan: 2, OnCurrentIndexChanged: func() {
				p.loadConnections("")
				p.updateControls()
			}},
			ui.Label{Text: "Connection", Row: 1},
			ui.ComboBox{AssignTo: &p.connection, Row: 1, Column: 1, ColumnSpan: 2, ToolTipText: "Saved server and sign-in details to use for this pair."},
			ui.Label{Text: "Remote folder", Row: 2},
			ui.LineEdit{AssignTo: &p.remote, Text: p.original.Remote, CueBanner: "/share/Folder", Row: 2, Column: 1, ToolTipText: "Path on the server to sync with the local folder."},
			ui.PushButton{AssignTo: &p.remoteBrowse, Text: "Browse…", Row: 2, Column: 2, OnClicked: p.browseRemote},
		}},
		ui.VSpacer{},
	}}
}

func (p *pairEditor) syncPage() ui.TabPage {
	return ui.TabPage{Title: "Sync rules", Layout: ui.VBox{Spacing: 10}, Children: []ui.Widget{
		ui.GroupBox{Title: "Sync behavior", Layout: ui.Grid{Columns: 2, Spacing: 8}, Children: []ui.Widget{
			ui.Label{Text: "Direction", Row: 0},
			ui.ComboBox{AssignTo: &p.direction, Model: directionLabels, Row: 0, Column: 1, OnCurrentIndexChanged: p.updateControls},
			ui.Label{Text: "One-way mode", Row: 1},
			ui.ComboBox{AssignTo: &p.mode, Model: oneWayLabels[:2], CurrentIndex: 0, Row: 1, Column: 1, OnCurrentIndexChanged: p.updateRuleHelp},
			ui.Label{Text: "When both sides change", Row: 2},
			ui.ComboBox{AssignTo: &p.conflict, Model: conflictLabels, Row: 2, Column: 1, OnCurrentIndexChanged: p.updateRuleHelp},
			ui.Label{AssignTo: &p.modeHint, Row: 3, ColumnSpan: 2, NoPrefix: true},
		}},
		p.moveSourceGroup(),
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
			pairCheck(&p.autoDeletes, "Apply deletions during automatic sync", p.original.AutoDeletes, "Automatically move removed files to trash in two-way or mirror mode. Leave this off to defer those deletions until a manual sync."),
		),
		pairOptionsGroup("Manual sync and change notices",
			pairCheck(&p.include, "Include this pair in Sync all", !p.original.Paused, "Include this pair when you click Sync all. Sync selected and automatic sync work independently."),
			pairCheck(&p.monitorLocal, "Show local folder changes while FolderSync is open", p.original.MonitorLocal, "Show a notice when local files change. The notice itself does not start a sync."),
		),
		pairOptionsGroup("Status",
			ui.ComboBox{AssignTo: &p.status, Model: []string{"Active", "Inactive"}, CurrentIndex: statusIndex(p.original.Disabled),
				ToolTipText: "Inactive stops all syncing and folder monitoring for this pair until you set it to Active again."},
		),
		ui.VSpacer{},
	}}
}

func (p *pairEditor) transferPage() ui.TabPage {
	return ui.TabPage{Title: "Transfers", Layout: ui.VBox{Spacing: 10}, Children: []ui.Widget{
		ui.GroupBox{Title: "SFTP files at a time", Layout: ui.Grid{Columns: 2, Spacing: 8}, Children: []ui.Widget{
			ui.Label{Text: "Simultaneous uploads", Row: 0},
			ui.ComboBox{AssignTo: &p.uploadFiles, Model: transferChoices(), Row: 0, Column: 1, ToolTipText: "Automatic sends small files several at once and measures whether a second large file raises the total speed. A number fixes how many files upload at once."},
			ui.Label{Text: "Simultaneous downloads", Row: 1},
			ui.ComboBox{AssignTo: &p.downloadFiles, Model: transferChoices(), Row: 1, Column: 1,
				ToolTipText: "Automatic measures what the connection gains from one more file. A number fixes how many files download at once. Downloads that share a linked destination run one at a time."},
		}},
		ui.Label{AssignTo: &p.transferHint, NoPrefix: true},
		pairOptionsGroup("File links",
			pairCheck(&p.follow, "Follow symbolic links and junctions", p.original.FollowLinks, "Sync the targets of local links and junctions. A target can be outside the selected folder."),
			pairCheck(&p.hardLinks, "Keep hard links intact (write downloads in place)", p.original.PreserveHardlinks, "Write downloaded content to the existing file so every hard link continues to point to it."),
		),
		ui.VSpacer{},
	}}
}

func pairOptionsGroup(title string, options ...ui.Widget) ui.GroupBox {
	return ui.GroupBox{Title: title, Layout: ui.HBox{Spacing: 8}, Children: []ui.Widget{
		ui.Composite{Layout: ui.VBox{MarginsZero: true, Spacing: 5}, Children: options},
		ui.HSpacer{},
	}}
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

func (p *pairEditor) updateControls() {
	if p.save == nil || p.transferHint == nil {
		return
	}
	idle := !p.job.active
	for _, control := range []walk.Widget{p.name, p.local, p.remote, p.localBrowse, p.remoteBrowse, p.transport, p.connection, p.direction, p.follow, p.hardLinks, p.include, p.subfolders, p.systemFiles, p.monitorLocal, p.autoSync, p.save, p.cancel} {
		control.SetEnabled(idle)
	}
	p.includeBox.SetEnabled(idle)
	p.ignoreBox.SetEnabled(idle)
	p.save.SetEnabled(idle && !p.filterError)
	p.remoteBrowse.SetEnabled(idle && len(p.profiles) > 0)
	twoWay := p.direction.CurrentIndex() == 2
	modeCount := 2
	if p.direction.CurrentIndex() == 0 {
		modeCount = len(oneWayLabels)
	}
	if len(p.mode.Model().([]string)) != modeCount {
		index := p.mode.CurrentIndex()
		p.mode.SetModel(oneWayLabels[:modeCount])
		if index < 0 || index >= modeCount {
			index = 0
		}
		p.mode.SetCurrentIndex(index)
	}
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
		hint = "WebDAV transfers one file at a time. To set limits, choose SFTP or FTP under Folders."
	case p.direction.CurrentIndex() == 0:
		hint = "This pair is set to Upload only. The download limit is disabled."
	case p.direction.CurrentIndex() == 1:
		hint = "This pair is set to Download only. The upload limit is disabled."
	}
	p.transferHint.SetText(hint)
	p.transferHint.SetVisible(hint != "")
}

func (p *pairEditor) updateRuleHelp() {
	if p.modeHint == nil || p.autoDeletes == nil {
		return
	}
	direction := max(0, p.direction.CurrentIndex())
	p.direction.SetToolTipText([]string{
		"Send files from this computer to the server. Changes on the server do not change local files.",
		"Get files from the server. Changes on this computer do not change remote files.",
		"Send and receive changes between this computer and the server.",
	}[direction])
	mode := max(0, p.mode.CurrentIndex())
	p.mode.SetToolTipText(oneWayTips[mode])
	conflict := max(0, p.conflict.CurrentIndex())
	p.conflict.SetToolTipText(conflictTips[conflict])
	hint := oneWayTips[mode]
	if direction == 2 {
		hint = conflictTips[conflict]
	}
	p.modeHint.SetText(hint)
	p.updateMoveSource()
}

func (p *pairEditor) prepareSave() {
	if p.job.active {
		return
	}
	pair := p.original
	pair.Name, pair.Local, pair.Remote = strings.TrimSpace(p.name.Text()), strings.TrimSpace(p.local.Text()), strings.TrimSpace(p.remote.Text())
	pair.Transport = p.protocol()
	if pair.Protocol() != config.ProtocolWebDAV {
		pair.UploadFiles = max(0, p.uploadFiles.CurrentIndex())
		pair.DownloadFiles = max(0, p.downloadFiles.CurrentIndex())
	}
	if len(p.profiles) == 0 {
		p.message.SetText("Save a connection for this protocol first.")
		return
	}
	pair.ConnectionID = p.selectedConnection()
	pair.Direction = directions[max(0, p.direction.CurrentIndex())]
	pair.OneWayMode = oneWayModes[max(0, p.mode.CurrentIndex())]
	pair.Conflict = conflictModes[max(0, p.conflict.CurrentIndex())]
	pair.FollowLinks, pair.PreserveHardlinks, pair.Paused = p.follow.Checked(), p.hardLinks.Checked(), !p.include.Checked()
	pair.MonitorLocal = p.monitorLocal.Checked()
	pair.AutoSync = p.autoSync.Checked()
	pair.AutoDeletes = pair.AutoSync && p.autoDeletes.Checked()
	pair.CheckSeconds = config.ClampCheckSeconds(int(p.checkSeconds.Value()))
	pair.Disabled = p.status.CurrentIndex() == 1
	pair.Include, pair.Ignore = config.FilterLines(p.includeBox.Text()), config.FilterLines(p.ignoreBox.Text())
	pair.SkipSubfolders = !p.subfolders.Checked()
	pair.SyncTempFiles = !p.systemFiles.Checked()
	pair.MoveSource = p.moveSource.Checked() && p.moveSourceAllowed()
	pair.DeleteSourcePermanently = pair.MoveSource && p.deleteSource.Checked()
	pair.TrashDays = int(p.trashDays.Value())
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
		!confirm(p.dialog, "Use mirror mode?", "Mirror mode moves files to trash on the destination when the source does not have them.") {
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
	}
}

func (p *pairEditor) hasConnection(protocol string) bool {
	return slices.ContainsFunc(p.owner.app.ConnectionSummaries(), func(c core.ConnectionSummary) bool {
		return c.Protocol == protocol && c.Address != ""
	})
}

func (p *pairEditor) loadConnections(id string) {
	if p.connection == nil {
		return
	}
	p.profiles = nil
	var names []string
	for _, c := range p.owner.app.ConnectionSummaries() {
		if c.Protocol == p.protocol() && c.Address != "" {
			p.profiles = append(p.profiles, c)
			names = append(names, c.Label())
		}
	}
	p.connection.SetModel(names)
	if p.remoteBrowse != nil {
		p.remoteBrowse.SetEnabled(len(names) > 0 && !p.job.active)
	}
	if len(names) > 0 {
		p.connection.SetCurrentIndex(max(0, slices.IndexFunc(p.profiles, func(c core.ConnectionSummary) bool { return c.ID == id })))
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
	switch p.transport.CurrentIndex() {
	case 1:
		return config.ProtocolSFTP
	case 2:
		return config.ProtocolFTP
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
	}
}

func chooseLocationChange(owner walk.Form, preview core.ChangePreview) (string, error) {
	var dialog *walk.Dialog
	var cancel *walk.PushButton
	choice := ""
	keepDates := ui.PushButton{Text: "Keep WebDAV dates", Visible: preview.CanKeepWebDAVDates, OnClicked: func() { choice = core.ChangeKeepWebDAVDates; dialog.Accept() }}
	title, prompt := "Change folder location", "Choose what to do with the files at the previous location."
	if preview.ProtocolChanged || preview.ConnectionChanged {
		title, prompt = "Change connection", "Compare the folders again using the new connection."
	}
	description := preview.RescanEffect
	if preview.CanMove {
		description = preview.MoveHow + "\r\n\r\n" + description
	} else {
		description = "The folder cannot be moved because " + preview.MoveBlocked + ".\r\n\r\n" + description
	}
	if preview.Running {
		description += "\r\n\r\nThis change stops the sync currently running for this pair."
	}
	if preview.CanKeepWebDAVDates {
		description += "\r\n\r\nIf both connections point to the same remote folder, choose Keep WebDAV dates. FolderSync reads matching files through both connections and restores valid saved dates on the server at whole-second precision. This step uploads no files. Pause sync on other devices while it runs."
	}
	change := ui.Dialog{
		AssignTo: &dialog, Title: title, Font: desktopFont, CancelButton: &cancel,
		Layout: ui.VBox{}, MinSize: ui.Size{Width: 650, Height: 320},
		Children: []ui.Widget{
			ui.Label{Text: prompt},
			ui.TextEdit{ReadOnly: true, VScroll: true, Text: description},
			ui.Composite{Layout: ui.HBox{MarginsZero: true}, Children: []ui.Widget{
				ui.HSpacer{},
				ui.PushButton{AssignTo: &cancel, Text: "Cancel", OnClicked: func() { dialog.Cancel() }},
				ui.PushButton{Text: "Use new location", OnClicked: func() { choice = core.ChangeRescan; dialog.Accept() }},
				keepDates,
				ui.PushButton{Text: "Move folder", Enabled: preview.CanMove, OnClicked: func() { choice = core.ChangeMove; dialog.Accept() }},
			}},
		},
	}
	if err := change.Create(owner); err != nil {
		return "", err
	}
	defer dialog.Dispose()
	placeDialogOnOwnerMonitor(dialog, owner)
	dialog.Run()
	return choice, nil
}

type remoteBrowser struct {
	connectionID          string
	protocol              string
	app                   *core.App
	dialog                *walk.Dialog
	address, newName      *walk.LineEdit
	list                  *walk.TableView
	ledger                *ledger
	message               *walk.TextEdit
	newRow                *walk.Composite
	up, goTo, use, cancel *walk.PushButton
	newFolder, makeFolder *walk.PushButton
	current               core.Listing
	selected              string
	reveal                string // select after the next listing
	job                   uiJob
}

type folderRow struct{ Name string }

func (b *remoteBrowser) run(owner walk.Form, initial string) (string, error) {
	if err := b.create(owner, initial); err != nil {
		return "", err
	}
	defer b.dialog.Dispose()
	b.load(b.address.Text())
	b.dialog.Run()
	return b.selected, nil
}

func (b *remoteBrowser) create(owner walk.Form, initial string) error {
	b.ledger = newLedger(func(row, _ int) ledgerCell {
		if row < len(b.current.Dirs) {
			return ledgerCell{text: path.Base(b.current.Dirs[row])}
		}
		return ledgerCell{}
	})
	view := ui.Dialog{
		AssignTo: &b.dialog, Title: "Browse remote folders", Font: desktopFont, CancelButton: &b.cancel, DefaultButton: &b.goTo,
		MinSize: ui.Size{Width: 640, Height: 520},
		Layout:  ui.VBox{Margins: ui.Margins{Left: 16, Top: 14, Right: 16, Bottom: 14}, Spacing: 10},
		Children: []ui.Widget{
			ui.Label{Text: "Enter a shared folder path such as /share-name, then choose Go.", TextColor: mutedText},
			ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 8}, Children: []ui.Widget{
				ui.PushButton{AssignTo: &b.up, Text: "Up", OnClicked: func() { b.load(b.current.Parent) }},
				ui.LineEdit{AssignTo: &b.address, Text: remotePath(initial), CueBanner: "/share-name", OnTextChanged: b.updateControls},
				ui.PushButton{AssignTo: &b.goTo, Text: "Go", OnClicked: func() { b.load(b.address.Text()) }},
			}},
			ui.TableView{
				AssignTo: &b.list, Model: []folderRow{}, CustomHeaderHeight: systemHeaderHeight(), LastColumnStretched: true,
				StyleCell:       b.ledger.styleCell,
				Columns:         []ui.TableViewColumn{{Name: "Name", Title: "Folder"}},
				OnItemActivated: b.enterFolder, OnCurrentIndexChanged: b.updateControls,
				MinSize: ui.Size{Height: 200}, StretchFactor: 10,
			},
			ui.Composite{AssignTo: &b.newRow, Visible: false, Layout: ui.HBox{MarginsZero: true, Spacing: 8}, Children: []ui.Widget{
				ui.Label{Text: "New folder name"},
				ui.LineEdit{AssignTo: &b.newName, MaxLength: 255, OnTextChanged: b.updateControls},
				ui.PushButton{AssignTo: &b.makeFolder, Text: "Create", OnClicked: b.createFolder},
				ui.PushButton{Text: "Cancel", OnClicked: func() { b.showNewFolder(false) }},
			}},
			ui.TextEdit{AssignTo: &b.message, ReadOnly: true, VScroll: true, TextColor: mutedText,
				MinSize: ui.Size{Height: 48}, MaxSize: ui.Size{Height: 72}},
			ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 8}, Children: []ui.Widget{
				ui.PushButton{AssignTo: &b.newFolder, Text: "New folder…", OnClicked: func() { b.showNewFolder(true) }},
				ui.HSpacer{},
				ui.PushButton{AssignTo: &b.cancel, Text: "Cancel", OnClicked: func() { b.dialog.Cancel() }},
				ui.PushButton{AssignTo: &b.use, Text: "Use this folder", Font: primaryFont, OnClicked: b.useFolder},
			}},
		},
	}
	if err := view.Create(owner); err != nil {
		return err
	}
	placeDialogOnOwnerMonitor(b.dialog, owner)
	b.ledger.attach(b.list)
	setRowHeight(b.list, tableRowHeight)
	followDPI(b.dialog, func() { setRowHeight(b.list, tableRowHeight) })
	b.dialog.Closing().Attach(func(canceled *bool, reason walk.CloseReason) { *canceled = b.job.active })
	b.updateControls()
	return nil
}

func (b *remoteBrowser) enterFolder() {
	if next := b.highlightedFolder(); b.hasListing() && next != "" {
		b.load(next)
	}
}

// say shows a status line, in the error color when failed.
func (b *remoteBrowser) say(text string, failed bool) {
	color := mutedText
	if failed {
		color = errorInk
	}
	b.message.SetTextColor(color)
	b.message.SetText(text)
}

func (b *remoteBrowser) load(address string) {
	if b.job.active {
		return
	}
	folder := remotePath(address)
	b.say("Loading remote folders…", false)
	b.job.start(b.dialog, func() func() {
		protocol := (config.Pair{Transport: b.protocol}).Protocol()
		listing, err := b.app.BrowseRemoteConnection(context.Background(), folder, protocol, b.connectionID)
		return func() {
			reveal := b.reveal
			b.reveal = ""
			if err != nil {
				message := plainError(err, core.Where{Remote: folder})
				if folder == "/" {
					message += "\r\nYou can also try entering the path of a shared folder you already know."
				}
				b.say(message, true)
			} else {
				b.current = listing
				b.address.SetText(listing.Path)
				rows := make([]folderRow, len(listing.Dirs))
				for i, child := range listing.Dirs {
					rows[i] = folderRow{path.Base(child)}
				}
				b.list.SetModel(rows)
				b.list.SetCurrentIndex(slices.Index(listing.Dirs, reveal))
				if i := b.list.CurrentIndex(); i >= 0 {
					b.list.EnsureItemVisible(i)
				}
				text := "Select a folder to map it. Double-click to browse inside it."
				if len(rows) == 0 {
					text = "This folder has no visible subfolders."
					if folder == "/" {
						text = "The server root has no visible shares. Enter a known share path or check the account's permissions."
					}
				}
				if reveal != "" {
					text = "Created " + path.Base(reveal) + ". It is selected."
				}
				b.say(text, false)
			}
			b.updateControls()
		}
	})
	b.updateControls()
}

func (b *remoteBrowser) showNewFolder(show bool) {
	if b.job.active {
		return
	}
	b.newRow.SetVisible(show)
	b.newName.SetText("")
	if show {
		b.dialog.SetDefaultButton(b.makeFolder)
		b.newName.SetFocus()
		b.say("Type a name for the new folder in "+b.current.Path+".", false)
	} else {
		b.dialog.SetDefaultButton(b.goTo)
		b.say("Select a folder to map it. Double-click to browse inside it.", false)
	}
	b.updateControls()
}

func (b *remoteBrowser) createFolder() {
	if b.job.active || !b.hasListing() {
		return
	}
	existing := slices.Clone(b.current.Dirs)
	name, err := core.CheckFolderName(b.newName.Text(), existing)
	if err != nil {
		b.say(sentence(err), true)
		b.newName.SetFocus()
		return
	}
	parent := b.current.Path
	b.say("Creating "+name+"…", false)
	b.job.start(b.dialog, func() func() {
		protocol := (config.Pair{Transport: b.protocol}).Protocol()
		created, err := b.app.CreateRemoteFolder(context.Background(), parent, name, protocol, b.connectionID, existing)
		return func() {
			if err != nil {
				b.say(sentence(err), true)
				b.updateControls()
				return
			}
			b.newRow.SetVisible(false)
			b.dialog.SetDefaultButton(b.goTo)
			b.reveal = created
			b.load(parent)
		}
	})
	b.updateControls()
}

// sentence capitalizes an error for display.
func sentence(err error) string {
	text := err.Error()
	if text == "" {
		return text
	}
	text = strings.ToUpper(text[:1]) + text[1:]
	if !strings.HasSuffix(text, ".") {
		text += "."
	}
	return text
}

func (b *remoteBrowser) updateControls() {
	if b.cancel == nil || b.use == nil || b.makeFolder == nil {
		return
	}
	idle := !b.job.active
	b.address.SetEnabled(idle)
	b.list.SetEnabled(b.hasListing())
	b.goTo.SetEnabled(idle)
	b.up.SetEnabled(idle && b.current.Parent != "")
	b.use.SetEnabled(b.hasListing())
	b.newFolder.SetEnabled(b.hasListing() && !b.newRow.Visible())
	b.newName.SetEnabled(idle)
	b.makeFolder.SetEnabled(b.hasListing() && strings.TrimSpace(b.newName.Text()) != "")
	if b.highlightedFolder() == "" {
		b.use.SetText("Use this folder")
	} else {
		b.use.SetText("Use selected folder")
	}
	b.cancel.SetEnabled(idle)
}

func remotePath(address string) string {
	return path.Clean("/" + strings.TrimSpace(address))
}

func (b *remoteBrowser) hasListing() bool {
	return !b.job.active && b.current.Path != "" && remotePath(b.address.Text()) == b.current.Path
}

func (b *remoteBrowser) highlightedFolder() string {
	if i := b.list.CurrentIndex(); i >= 0 && i < len(b.current.Dirs) {
		return b.current.Dirs[i]
	}
	return ""
}

func (b *remoteBrowser) useFolder() {
	if !b.hasListing() {
		return
	}
	b.selected = b.highlightedFolder()
	if b.selected == "" {
		b.selected = b.current.Path
	}
	b.dialog.Accept()
}

func statusIndex(inactive bool) int {
	if inactive {
		return 1
	}
	return 0
}

// plainError shows an error in plain words. Errors FolderSync does not
// recognize are its own messages, shown as a sentence.
func plainError(err error, w core.Where) string {
	f := core.Describe(err, w)
	if f.Generic {
		return sentence(err)
	}
	return f.Text() + "\r\nDetails: " + f.Detail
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
