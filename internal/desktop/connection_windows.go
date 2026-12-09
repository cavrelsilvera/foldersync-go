package desktop

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"

	"foldersync/internal/config"
	"foldersync/internal/core"
	"foldersync/internal/dav"
)

type connectionPage struct {
	owner                      *desktop
	profile                    profilePicker
	url, username, password    *walk.LineEdit
	cert, message              *walk.Label
	details                    *walk.TextEdit
	test, save, approve, clear *walk.PushButton
	job                        uiJob
	saved                      core.ServerView
	pin, pinURL                string
	allowExpired               bool
	candidate                  *dav.CertInfo
}

func (p *connectionPage) page() ui.TabPage {
	return ui.TabPage{Title: "WebDAV", Layout: ui.VBox{Margins: pageMargins, Spacing: 12}, Children: []ui.Widget{
		p.profile.row(p.loadProfile),
		ui.GroupBox{Title: "WebDAV over HTTPS", Layout: ui.Grid{Columns: 2, Margins: pageMargins, Spacing: 8}, Children: []ui.Widget{
			ui.Label{Text: "WebDAV address", Row: 0, Column: 0},
			ui.LineEdit{AssignTo: &p.url, CueBanner: "https://nas.example.com:5006", Row: 0, Column: 1, OnTextChanged: p.changed},
			ui.Label{Text: "User name", Row: 1, Column: 0},
			ui.LineEdit{AssignTo: &p.username, Row: 1, Column: 1, OnTextChanged: p.changed},
			ui.Label{Text: "Password", Row: 2, Column: 0},
			ui.LineEdit{AssignTo: &p.password, PasswordMode: true, Row: 2, Column: 1, OnTextChanged: p.changed},
		}},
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

func (p *connectionPage) selectProfile(id string) {
	p.profile.reload(p.owner.app, config.ProtocolWebDAV, id)
	p.loadProfile()
}

func (p *connectionPage) loadProfile() {
	selection := p.profile.selection()
	p.profile.name.SetText(selection.Name)
	settings, err := p.owner.app.WebDAVSettings(selection.ID)
	if err != nil {
		p.message.SetText(err.Error())
		return
	}
	p.load(settings)
}

func (p *connectionPage) load(saved core.ServerView) {
	p.saved = saved
	p.url.SetText(saved.URL)
	p.username.SetText(saved.Username)
	p.password.SetText("")
	p.pin, p.pinURL, p.allowExpired = saved.Pinned, saved.URL, saved.AllowExpired
	if saved.HasPassword {
		p.password.SetCueBanner("Saved for this account")
	} else {
		p.password.SetCueBanner("Enter your server password")
	}
	text := "Uses Windows certificate trust."
	if saved.Pinned != "" {
		text = "Using the approved server certificate."
		if saved.PinnedCert != nil && !saved.PinnedCert.NotAfter.IsZero() {
			text = "Approved server certificate expires " + saved.PinnedCert.NotAfter.Local().Format("2 Jan 2006") + "."
		}
	}
	if saved.CertWarning != "" {
		text = saved.CertWarning
	}
	p.message.SetText("Test the connection or review the saved certificate.")
	if saved.Pinned != "" {
		p.details.SetText("Approved SHA-256 fingerprint\r\n" + saved.Pinned)
	} else {
		p.details.SetText("")
	}
	p.updateControls()
	p.cert.SetText(text)
}

func connectionURL(raw string) string {
	if u, err := dav.ParseURL(raw); err == nil {
		return strings.TrimRight(u.String(), "/")
	}
	return strings.TrimSpace(raw)
}

func (p *connectionPage) changed() {
	if !p.owner.ready {
		return
	}
	p.candidate = nil
	p.details.SetText("")
	p.updateControls()
}

func (p *connectionPage) updateControls() {
	idle := !p.job.active
	p.profile.enabled(idle)
	p.url.SetEnabled(idle)
	p.username.SetEnabled(idle)
	p.password.SetEnabled(idle)
	p.test.SetEnabled(idle)
	p.save.SetEnabled(idle)
	p.approve.SetEnabled(idle && p.candidate != nil)
	hasPin := p.pin != "" && p.pinURL == connectionURL(p.url.Text())
	p.clear.SetEnabled(idle && hasPin)
	if hasPin {
		p.cert.SetText("Certificate approval is scoped to this server address.")
	} else {
		p.cert.SetText("Uses Windows certificate trust.")
	}
}

func (p *connectionPage) input() (core.ServerInput, error) {
	address := connectionURL(p.url.Text())
	if _, err := dav.ParseURL(address); err != nil {
		return core.ServerInput{}, err
	}
	in := core.ServerInput{ConnectionID: p.profile.selection().ID, Name: p.profile.name.Text(), URL: address, Username: strings.TrimSpace(p.username.Text())}
	if in.Username == "" {
		return in, errors.New("Enter the server user name.")
	}
	if password := p.password.Text(); password != "" {
		in.Password = &password
	} else if !p.saved.HasPassword || address != connectionURL(p.saved.URL) || in.Username != p.saved.Username {
		return in, errors.New("Enter the password for this server address and user name.")
	}
	if address == p.pinURL {
		in.Pinned, in.AllowExpired = p.pin, p.allowExpired
	}
	return in, nil
}

func (p *connectionPage) testConnection() {
	if p.job.active {
		return
	}
	in, err := p.input()
	if err != nil {
		p.message.SetText(err.Error())
		return
	}
	p.candidate = nil
	p.message.SetText("Testing HTTPS and WebDAV…")
	p.details.SetText("")
	p.job.start(p.owner.window, func() func() {
		result := p.owner.app.TestServer(context.Background(), in)
		return func() {
			if result.NeedsApproval {
				p.candidate = result.Cert
			}
			p.updateControls()
			if result.OK {
				p.message.SetText("The connection works. Select Save connection to apply these settings.")
			} else if result.NeedsApproval {
				p.message.SetText("Review the certificate details. Approve it only after verifying its fingerprint.")
			} else {
				p.message.SetText("The connection test failed. See the details below.")
			}
			p.details.SetText(diagnosisText(result))
		}
	})
	p.updateControls()
}

func (p *connectionPage) approveCertificate() {
	c := p.candidate
	if c == nil {
		return
	}
	text := "Approve this server certificate for FolderSync? Verify the SHA-256 fingerprint with your server first.\n\n" + c.Fingerprint
	if c.DateProblem() {
		text += "\n\nThe certificate is outside its validity dates. Approving it here will permit this exact certificate despite those dates."
	}
	if confirm(p.owner.window, "Approve server certificate?", text) {
		p.pin, p.pinURL, p.allowExpired = c.Fingerprint, connectionURL(p.url.Text()), c.DateProblem()
		p.testConnection()
	}
}

func (p *connectionPage) clearPin() {
	p.pin, p.pinURL, p.allowExpired = "", "", false
	p.details.SetText("")
	p.message.SetText("Select Save connection to remove the approval.")
	p.updateControls()
}

func (p *connectionPage) saveConnection() {
	if p.job.active {
		return
	}
	in, err := p.input()
	if err != nil {
		p.message.SetText(err.Error())
		return
	}
	p.message.SetText("Saving connection…")
	p.job.start(p.owner.window, func() func() {
		id, err := p.owner.app.SaveWebDAV(in)
		return func() {
			if err != nil {
				p.message.SetText(err.Error())
			} else {
				p.selectProfile(id)
				p.message.SetText("WebDAV connection saved.")
				p.owner.refresh()
			}
			p.updateControls()
		}
	})
	p.updateControls()
}

func diagnosisText(result dav.Diagnosis) string {
	var text strings.Builder
	for _, step := range result.Steps {
		outcome := "Failed"
		if step.OK {
			outcome = "Passed"
		}
		fmt.Fprintf(&text, "%s  %s  —  %s\r\n", outcome, step.Name, step.Detail)
	}
	if result.Error != "" {
		fmt.Fprintf(&text, "\r\n%s\r\n", result.Error)
	}
	if c := result.Cert; c != nil {
		fmt.Fprintf(&text, "\r\nCertificate\r\nIssued to   %s\r\nIssued by   %s\r\nHosts       %s\r\nValid from  %s\r\nValid until %s\r\nSHA-256     %s\r\n",
			c.Subject, c.Issuer, strings.Join(c.Names, ", "), c.NotBefore.Local().Format("2 Jan 2006 15:04"),
			c.NotAfter.Local().Format("2 Jan 2006 15:04"), c.Fingerprint)
		for _, problem := range c.Problems {
			fmt.Fprintf(&text, "%s\r\n", problem.Text)
		}
		for _, entry := range c.Chain {
			fmt.Fprintf(&text, "%s  %s  (%s to %s)\r\n", entry.Role, entry.Subject,
				entry.NotBefore.Local().Format("2 Jan 2006"), entry.NotAfter.Local().Format("2 Jan 2006"))
		}
	}
	return text.String()
}
