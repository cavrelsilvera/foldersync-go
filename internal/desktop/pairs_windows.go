package desktop

import (
	"context"
	"path"
	"slices"
	"strings"

	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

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
	themeForm(dialog)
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
	themeForm(b.dialog)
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
