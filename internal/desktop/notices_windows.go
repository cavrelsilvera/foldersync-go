package desktop

import (
	"strings"

	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"

	"foldersync/internal/core"
	"foldersync/internal/notices"
)

func (d *desktop) aboutGroup() ui.GroupBox {
	return ui.GroupBox{Title: "About", Layout: ui.HBox{Margins: pageMargins, Spacing: 12}, Children: []ui.Widget{
		ui.Label{Text: "FolderSync " + core.Version},
		ui.PushButton{Text: "Third-party notices…", OnClicked: d.showNotices},
		ui.HSpacer{},
	}}
}

// showNotices lists the licences of the software built into FolderSync.
func (d *desktop) showNotices() {
	var dialog *walk.Dialog
	var close *walk.PushButton
	text := strings.ReplaceAll(notices.Text, "\n", "\r\n")
	if err := (ui.Dialog{
		Title: "Third-party notices", AssignTo: &dialog, Font: desktopFont, MinSize: ui.Size{Width: 720, Height: 560},
		Layout: ui.VBox{Margins: ui.Margins{Left: 16, Top: 12, Right: 16, Bottom: 14}, Spacing: 10}, CancelButton: &close, DefaultButton: &close,
		Children: []ui.Widget{
			ui.TextEdit{Text: text, ReadOnly: true, VScroll: true, Font: ui.Font{Family: "Consolas", PointSize: 9}, Background: ui.SolidColorBrush{Color: base100}},
			ui.Composite{Layout: ui.HBox{MarginsZero: true}, Children: []ui.Widget{
				ui.HSpacer{},
				ui.PushButton{AssignTo: &close, Text: "Close", OnClicked: func() { dialog.Cancel() }},
			}},
		},
	}).Create(d.window); err != nil {
		d.report(err)
		return
	}
	themeForm(dialog)
	defer dialog.Dispose()
	placeDialogOnOwnerMonitor(dialog, d.window)
	dialog.Run()
}
