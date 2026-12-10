package desktop

import (
	"context"
	"strings"

	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

type sftpPage struct {
	owner                                    *desktop
	profile                                  profilePicker
	address, username, password, fingerprint *walk.LineEdit
	limit                                    *walk.LineEdit
	message                                  *walk.TextEdit
	test, save, resetResume                  *walk.PushButton
	resumeState                              *walk.Label
	job                                      uiJob
	noResume                                 bool
}

func (p *sftpPage) page() ui.TabPage {
	return ui.TabPage{Title: "SFTP", Layout: ui.VBox{Margins: pageMargins, Spacing: 12}, Children: []ui.Widget{
		p.profile.row(p.loadProfile),
		ui.GroupBox{Title: "SFTP over SSH", Layout: ui.Grid{Columns: 2, Margins: pageMargins, Spacing: 8}, Children: append([]ui.Widget{
			ui.Label{Text: "Host or host:port", Row: 0},
			ui.LineEdit{AssignTo: &p.address, CueBanner: "nas.example.com:22", Row: 0, Column: 1},
			ui.Label{Text: "User name", Row: 1},
			ui.LineEdit{AssignTo: &p.username, Row: 1, Column: 1},
			ui.Label{Text: "Password", Row: 2},
			ui.LineEdit{AssignTo: &p.password, PasswordMode: true, Row: 2, Column: 1},
			ui.Label{Text: "Verified host fingerprint", Row: 3},
			ui.LineEdit{AssignTo: &p.fingerprint, CueBanner: "SHA256:… or ssh-ed25519 255 …", Row: 3, Column: 1},
			ui.Label{Text: "Upload resume", Row: 4},
			ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 8}, Row: 4, Column: 1, Children: []ui.Widget{
				ui.Label{AssignTo: &p.resumeState},
				ui.PushButton{AssignTo: &p.resetResume, Text: "Reset", OnClicked: p.resetUploadResume},
				ui.HSpacer{},
			}},
		}, limitRow(&p.limit, 5, nil)...)},
		ui.Label{Text: "Paste a verified OpenSSH or WinSCP fingerprint, or use Test connection to see what the server offers.",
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

func (p *sftpPage) selectProfile(id string) {
	p.profile.reload(p.owner.app, config.ProtocolSFTP, id)
	p.loadProfile()
}

func (p *sftpPage) loadProfile() {
	selection := p.profile.selection()
	p.profile.name.SetText(selection.Name)
	settings, err := p.owner.app.SFTPSettingsFor(selection.ID)
	if err != nil {
		p.message.SetText(err.Error())
		return
	}
	p.message.SetText("")
	p.load(settings)
	p.updateControls()
}

func (p *sftpPage) load(saved core.SFTPView) {
	p.address.SetText(saved.Address)
	p.username.SetText(saved.Username)
	p.password.SetText("")
	if saved.HasPassword {
		p.password.SetCueBanner("Saved for this account")
	} else {
		p.password.SetCueBanner("Enter your SFTP password")
	}
	p.fingerprint.SetText(saved.Fingerprint)
	p.limit.SetText(core.FormatLimitMiB(saved.LimitKBps))
	p.showResume(saved.NoUploadResume)
}

func (p *sftpPage) run(save bool) {
	if p.job.active {
		return
	}
	limit, err := core.ParseLimitMiB(p.limit.Text())
	if err != nil {
		p.message.SetText(err.Error())
		return
	}
	input := core.SFTPInput{ConnectionID: p.profile.selection().ID, Name: p.profile.name.Text(), SFTPServer: config.SFTPServer{
		Address: p.address.Text(), Username: p.username.Text(), Fingerprint: p.fingerprint.Text(), LimitKBps: limit,
	}}
	if password := p.password.Text(); password != "" {
		input.Password = &password
	}
	p.message.SetText("Connecting to the SFTP server…")
	p.job.start(p.owner.window, func() func() {
		if save {
			id, err := p.owner.app.SaveSFTPConnection(context.Background(), input)
			return func() {
				if err != nil {
					p.message.SetText(err.Error())
				} else {
					p.selectProfile(id)
					p.message.SetText("SFTP connection saved. Select SFTP in the folder pair you want to use.")
					p.owner.refresh()
				}
				p.updateControls()
			}
		}
		result := p.owner.app.TestSFTP(context.Background(), input)
		return func() {
			text := result.Error
			if result.OK {
				text = "SFTP sign-in succeeded. Select Save connection to use it for folder pairs."
				if result.ResumeText != "" {
					text += "\r\n\r\n" + result.ResumeText
				}
				if result.Resume != "" {
					p.showResume(result.Resume == "off")
				}
			} else {
				if result.Fingerprint != "" {
					// A separate line makes the fingerprint easy to copy.
					text = strings.TrimSpace(strings.TrimSuffix(text, result.Fingerprint)) + "\r\n\r\n" + result.Fingerprint
				}
				if result.Detail != "" {
					text += "\r\n\r\nDetails: " + result.Detail
				}
			}
			p.message.SetText(text)
			p.updateControls()
		}
	})
	p.updateControls()
}

func (p *sftpPage) updateControls() {
	p.profile.enabled(!p.job.active)
	for _, control := range []walk.Widget{p.address, p.username, p.password, p.fingerprint, p.limit, p.test, p.save} {
		control.SetEnabled(!p.job.active)
	}
	p.resetResume.SetEnabled(!p.job.active && p.noResume)
}

func (p *sftpPage) resetUploadResume() {
	if err := p.owner.app.ResetUploadResume(p.profile.selection().ID); err != nil {
		p.message.SetText(err.Error())
		return
	}
	p.loadProfile()
	p.message.SetText("Uploads to this connection resume partial files again.")
}

func (p *sftpPage) showResume(off bool) {
	p.noResume = off
	if off {
		p.resumeState.SetText("Off: this server doesn't allow reopening files, so uploads start from the beginning")
	} else {
		p.resumeState.SetText("On")
	}
	p.updateControls()
}
