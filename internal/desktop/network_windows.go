package desktop

import (
	"context"
	"strings"

	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

// networkPage edits network folder connections: a share, mapped drive or
// any folder Windows can open with the signed-in user. It has no sign-in.
type networkPage struct {
	owner              *desktop
	profile            profilePicker
	path               *walk.LineEdit
	browse, test, save *walk.PushButton
	message            *walk.TextEdit
	job                uiJob
}

func (p *networkPage) page() ui.TabPage {
	return ui.TabPage{Title: "Network folder", Layout: ui.VBox{Margins: pageMargins, Spacing: 12}, Children: []ui.Widget{
		p.profile.row(p.loadProfile),
		ui.GroupBox{Title: "Network folder", Layout: ui.Grid{Columns: 2, Margins: pageMargins, Spacing: 8}, Children: []ui.Widget{
			ui.Label{Text: "Folder", Row: 0},
			ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 8}, Row: 0, Column: 1, Children: []ui.Widget{
				ui.LineEdit{AssignTo: &p.path, CueBanner: `\\server\share\folder or Z:\folder`},
				ui.PushButton{AssignTo: &p.browse, Text: "Browse…", OnClicked: p.browseFolder},
			}},
			ui.Label{Text: "Sign-in", Row: 1},
			ui.Label{Text: "Uses your Windows sign-in, the same as File Explorer.", NoPrefix: true, Row: 1, Column: 1},
		}},
		ui.Label{Text: "The folder pair's server folder is a folder inside this one. If Windows asks for a password for the share, open it once in File Explorer first.",
			TextColor: mutedText},
		ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 8}, Children: []ui.Widget{
			ui.PushButton{AssignTo: &p.test, Text: "Test connection", OnClicked: func() { p.run(false) }},
			ui.PushButton{AssignTo: &p.save, Text: "Save connection", Font: primaryFont, OnClicked: func() { p.run(true) }},
			ui.HSpacer{},
		}},
		ui.TextEdit{AssignTo: &p.message, ReadOnly: true, VScroll: true, MinSize: ui.Size{Height: 48}, StretchFactor: 10,
			Background: ui.SolidColorBrush{Color: base100}},
	}}
}

func (p *networkPage) selectProfile(id string) {
	p.profile.reload(p.owner.app, config.ProtocolNetwork, id)
	p.loadProfile()
}

func (p *networkPage) loadProfile() {
	selection := p.profile.selection()
	p.profile.name.SetText(selection.Name)
	settings, err := p.owner.app.NetworkSettingsFor(selection.ID)
	if err != nil {
		p.message.SetText(err.Error())
		return
	}
	p.path.SetText(settings.Path)
	p.message.SetText("")
	p.updateControls()
}

func (p *networkPage) browseFolder() {
	dialog := walk.FileDialog{Title: "Choose the network folder", FilePath: p.path.Text()}
	if ok, err := dialog.ShowBrowseFolder(p.owner.window); err != nil {
		p.message.SetText(err.Error())
	} else if ok {
		p.path.SetText(dialog.FilePath)
	}
}

func (p *networkPage) run(save bool) {
	if p.job.active {
		return
	}
	input := core.NetworkInput{ConnectionID: p.profile.selection().ID, Name: p.profile.name.Text(), Path: strings.TrimSpace(p.path.Text())}
	p.message.SetText("Opening the network folder…")
	p.job.start(p.owner.window, func() func() {
		if save {
			id, err := p.owner.app.SaveNetwork(context.Background(), input)
			return func() {
				if err != nil {
					p.message.SetText(err.Error())
				} else {
					p.selectProfile(id)
					p.message.SetText("Network folder saved. Select it in the folder pair you want to use.")
					p.owner.refresh()
				}
				p.updateControls()
			}
		}
		result := p.owner.app.TestNetwork(context.Background(), input)
		return func() {
			text := result.Message
			if result.Detail != "" {
				text += "\r\n\r\nDetails: " + result.Detail
			}
			p.message.SetText(text)
			p.updateControls()
		}
	})
	p.updateControls()
}

func (p *networkPage) updateControls() {
	p.profile.enabled(!p.job.active)
	for _, control := range []walk.Widget{p.path, p.browse, p.test, p.save} {
		control.SetEnabled(!p.job.active)
	}
}
