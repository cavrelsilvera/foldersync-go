package desktop

import (
	"context"
	"errors"
	"strings"

	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"

	"foldersync/internal/config"
	"foldersync/internal/core"
	"foldersync/internal/dav"
	"foldersync/internal/ftps"
)

// ftpPage edits FTP connections with explicit TLS. Certificate trust works
// as on the WebDAV page: Windows trust, or one approved certificate.
type ftpPage struct {
	owner                       *desktop
	profile                     profilePicker
	address, username, password *walk.LineEdit
	limit                       *walk.LineEdit
	cert, message               *walk.Label
	details                     *walk.TextEdit
	test, save, approve, clear  *walk.PushButton
	job                         uiJob
	saved                       core.FTPView
	pin, pinAddress             string
	allowExpired                bool
	candidate                   *dav.CertInfo
}

func (p *ftpPage) page() ui.TabPage {
	return ui.TabPage{Title: "FTP", Layout: ui.VBox{Margins: pageMargins, Spacing: 12}, Children: []ui.Widget{
		p.profile.row(p.loadProfile),
		ui.GroupBox{Title: "FTP with TLS", Layout: ui.Grid{Columns: 2, Margins: pageMargins, Spacing: 8}, Children: append([]ui.Widget{
			ui.Label{Text: "Host or host:port", Row: 0, Column: 0},
			ui.LineEdit{AssignTo: &p.address, CueBanner: "ftp.example.com:21", Row: 0, Column: 1, OnTextChanged: p.changed},
			ui.Label{Text: "User name", Row: 1, Column: 0},
			ui.LineEdit{AssignTo: &p.username, Row: 1, Column: 1, OnTextChanged: p.changed},
			ui.Label{Text: "Password", Row: 2, Column: 0},
			ui.LineEdit{AssignTo: &p.password, PasswordMode: true, Row: 2, Column: 1, OnTextChanged: p.changed},
			ui.Label{Text: "Encryption", Row: 3, Column: 0},
			ui.Label{Text: "TLS/SSL explicit encryption (AUTH TLS), passive mode", NoPrefix: true, Row: 3, Column: 1},
		}, limitRow(&p.limit, 4, nil)...)},
		ui.Label{AssignTo: &p.cert, NoPrefix: true, TextColor: mutedText},
		ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 8}, Children: []ui.Widget{
			ui.PushButton{AssignTo: &p.test, Text: "Test connection", OnClicked: p.testConnection},
			ui.PushButton{AssignTo: &p.save, Text: "Save connection", Font: primaryFont, OnClicked: p.saveConnection},
			ui.HSpacer{},
			ui.PushButton{AssignTo: &p.approve, Text: "Approve certificate…", OnClicked: p.approveCertificate},
			ui.PushButton{AssignTo: &p.clear, Text: "Remove approval", OnClicked: p.clearPin},
		}},
		ui.Label{AssignTo: &p.message, NoPrefix: true},
		ui.TextEdit{AssignTo: &p.details, ReadOnly: true, VScroll: true, MinSize: ui.Size{Height: 48}, StretchFactor: 10,
			Background: ui.SolidColorBrush{Color: base100}},
	}}
}

func (p *ftpPage) selectProfile(id string) {
	p.profile.reload(p.owner.app, config.ProtocolFTP, id)
	p.loadProfile()
}

func (p *ftpPage) loadProfile() {
	selection := p.profile.selection()
	p.profile.name.SetText(selection.Name)
	settings, err := p.owner.app.FTPSettingsFor(selection.ID)
	if err != nil {
		p.message.SetText(err.Error())
		return
	}
	p.load(settings)
}

func (p *ftpPage) load(saved core.FTPView) {
	p.saved = saved
	p.address.SetText(saved.Address)
	p.username.SetText(saved.Username)
	p.password.SetText("")
	p.limit.SetText(core.FormatLimitMiB(saved.LimitKBps))
	p.pin, p.pinAddress, p.allowExpired = saved.PinnedSHA256, saved.Address, saved.AllowExpired
	p.candidate = nil
	if saved.HasPassword {
		p.password.SetCueBanner("Saved for this account")
	} else {
		p.password.SetCueBanner("Enter your FTP password")
	}
	p.message.SetText("Test the connection or review the saved certificate.")
	if saved.PinnedSHA256 != "" {
		p.details.SetText("Approved SHA-256 fingerprint\r\n" + saved.PinnedSHA256)
	} else {
		p.details.SetText("")
	}
	p.updateControls()
	if saved.Pinned != nil && !saved.Pinned.NotAfter.IsZero() {
		p.cert.SetText("Approved server certificate expires " + saved.Pinned.NotAfter.Local().Format("2 Jan 2006") + ".")
	}
}

func ftpAddress(raw string) string {
	if address, err := ftps.Address(raw); err == nil {
		return address
	}
	return strings.TrimSpace(raw)
}

func (p *ftpPage) changed() {
	if !p.owner.ready {
		return
	}
	p.candidate = nil
	p.updateControls()
}

func (p *ftpPage) updateControls() {
	idle := !p.job.active
	p.profile.enabled(idle)
	for _, control := range []walk.Widget{p.address, p.username, p.password, p.limit, p.test, p.save} {
		control.SetEnabled(idle)
	}
	p.approve.SetEnabled(idle && p.candidate != nil)
	hasPin := p.pin != "" && p.pinAddress == ftpAddress(p.address.Text())
	p.clear.SetEnabled(idle && hasPin)
	if hasPin {
		p.cert.SetText("Certificate approval is scoped to this server address.")
	} else {
		p.cert.SetText("Uses Windows certificate trust.")
	}
}

func (p *ftpPage) input() (core.FTPInput, error) {
	address, err := ftps.Address(p.address.Text())
	if err != nil {
		return core.FTPInput{}, err
	}
	in := core.FTPInput{ConnectionID: p.profile.selection().ID, Name: p.profile.name.Text(), Address: address,
		Username: strings.TrimSpace(p.username.Text())}
	if in.Username == "" {
		return in, errors.New("Enter the FTP user name.")
	}
	if in.LimitKBps, err = core.ParseLimitMiB(p.limit.Text()); err != nil {
		return in, err
	}
	if password := p.password.Text(); password != "" {
		in.Password = &password
	} else if !p.saved.HasPassword || address != p.saved.Address || in.Username != p.saved.Username {
		return in, errors.New("Enter the password for this server and user name.")
	}
	if address == p.pinAddress {
		in.Pinned, in.AllowExpired = p.pin, p.allowExpired
	}
	return in, nil
}

func (p *ftpPage) testConnection() {
	if p.job.active {
		return
	}
	in, err := p.input()
	if err != nil {
		p.message.SetText(err.Error())
		return
	}
	p.candidate = nil
	p.message.SetText("Testing FTP with TLS…")
	p.details.SetText("")
	p.job.start(p.owner.window, func() func() {
		result := p.owner.app.TestFTP(context.Background(), in)
		return func() {
			if result.NeedsApproval {
				p.candidate = result.Cert
			}
			p.updateControls()
			switch {
			case result.OK:
				p.message.SetText("The connection works. Select Save connection to apply these settings.")
			case result.NeedsApproval:
				p.message.SetText("Review the certificate details. Approve it only after verifying its fingerprint.")
			default:
				p.message.SetText("The connection test failed. See the details below.")
			}
			p.details.SetText(diagnosisText(result))
		}
	})
	p.updateControls()
}

func (p *ftpPage) approveCertificate() {
	c := p.candidate
	if c == nil {
		return
	}
	text := "Approve this server certificate for FolderSync? Verify the SHA-256 fingerprint with your server first.\n\n" + c.Fingerprint
	if c.DateProblem() {
		text += "\n\nThe certificate is outside its validity dates. Approving it here will permit this exact certificate despite those dates."
	}
	if confirm(p.owner.window, "Approve server certificate?", text) {
		p.pin, p.pinAddress, p.allowExpired = c.Fingerprint, ftpAddress(p.address.Text()), c.DateProblem()
		p.testConnection()
	}
}

func (p *ftpPage) clearPin() {
	p.pin, p.pinAddress, p.allowExpired = "", "", false
	p.details.SetText("")
	p.message.SetText("Select Save connection to remove the approval.")
	p.updateControls()
}

func (p *ftpPage) saveConnection() {
	if p.job.active {
		return
	}
	in, err := p.input()
	if err != nil {
		p.message.SetText(err.Error())
		return
	}
	p.message.SetText("Signing in and saving the connection…")
	p.job.start(p.owner.window, func() func() {
		id, err := p.owner.app.SaveFTP(context.Background(), in)
		return func() {
			if err != nil {
				p.message.SetText(core.Describe(err, core.Where{}).Text())
				p.details.SetText(err.Error())
			} else {
				p.selectProfile(id)
				p.message.SetText("FTP connection saved. Select FTP in the folder pair you want to use.")
				p.owner.refresh()
			}
			p.updateControls()
		}
	})
	p.updateControls()
}
