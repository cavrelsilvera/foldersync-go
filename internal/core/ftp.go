package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/dav"
	"foldersync/internal/ftps"
)

// FTPView is a saved FTP connection for the editor.
type FTPView struct {
	config.FTPServer
	HasPassword bool `json:"hasPassword"`
}

// FTPInput carries the FTP connection form. A nil Password keeps the stored one.
type FTPInput struct {
	ConnectionID string  `json:"connectionId"`
	Name         string  `json:"name"`
	Address      string  `json:"address"`
	Username     string  `json:"username"`
	Password     *string `json:"password"`
	Pinned       string  `json:"pinned"`
	AllowExpired bool    `json:"allowExpired"`
	// LimitKBps is the bandwidth limit in KiB/s; 0 = full bandwidth.
	LimitKBps int `json:"limitKBps"`
}

func (a *App) FTPSettingsFor(id string) (FTPView, error) {
	if id == "" {
		id = NewConnectionID
	}
	profile, err := connectionInput(a.cfg.Get(), config.ProtocolFTP, id)
	if err != nil {
		return FTPView{}, err
	}
	if profile.FTP.Address == "" {
		return FTPView{}, nil
	}
	pass, _ := a.connectionPassword(profile)
	return FTPView{profile.FTP, pass != ""}, nil
}

func (a *App) ftpClient(ctx context.Context, profile config.Connection) (*ftps.Client, error) {
	server := profile.FTP
	if server.Address == "" {
		return nil, errors.New("set up the FTP connection first")
	}
	pass, err := a.connectionPassword(profile)
	if err != nil {
		return nil, err
	}
	if pass == "" {
		return nil, errors.New("no FTP password is saved for this connection; enter it under Connections")
	}
	return ftps.New(ctx, ftps.Options{Address: server.Address, User: server.Username, Password: pass,
		TLS: dav.TLSOptions{Pin: server.PinnedSHA256, AllowExpired: server.AllowExpired}})
}

// ftpInput checks the form and finds the password: the typed one, or the
// saved one while host and user stay the same.
func (a *App) ftpInput(in FTPInput) (config.Connection, config.FTPServer, string, error) {
	id := in.ConnectionID
	if id == "" {
		id = NewConnectionID
	}
	prior, err := connectionInput(a.cfg.Get(), config.ProtocolFTP, id)
	if err != nil {
		return prior, config.FTPServer{}, "", err
	}
	address, err := ftps.Address(in.Address)
	if err != nil {
		return prior, config.FTPServer{}, "", err
	}
	user := strings.TrimSpace(in.Username)
	if user == "" {
		return prior, config.FTPServer{}, "", errors.New("enter the FTP user name")
	}
	if err := checkLimit(in.LimitKBps); err != nil {
		return prior, config.FTPServer{}, "", err
	}
	pin := strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(in.Pinned))
	server := config.FTPServer{Address: address, Username: user, PinnedSHA256: pin, AllowExpired: in.AllowExpired && pin != "",
		LimitKBps: in.LimitKBps}
	if in.Password != nil && *in.Password != "" {
		return prior, server, *in.Password, nil
	}
	profile := prior
	profile.FTP = server
	if prior.ID == NewConnectionID || connectionTarget(profile) != connectionTarget(prior) {
		return prior, server, "", errors.New("enter the FTP password for this host and user")
	}
	pass, err := a.connectionPassword(prior)
	if err == nil && pass == "" {
		err = errors.New("enter the FTP password for this host and user")
	}
	return prior, server, pass, err
}

// TestFTP tries the connection stage by stage without saving anything.
func (a *App) TestFTP(ctx context.Context, in FTPInput) dav.Diagnosis {
	_, server, pass, err := a.ftpInput(in)
	if err != nil {
		return dav.Diagnosis{Error: err.Error(), Steps: []dav.Step{{Name: "Settings", Detail: err.Error()}}}
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	d := ftps.Diagnose(ctx, server.Address, server.Username, pass, dav.TLSOptions{Pin: server.PinnedSHA256, AllowExpired: server.AllowExpired})
	if d.Cert != nil {
		a.certMu.Lock()
		if a.tested == nil {
			a.tested = map[string]*dav.CertInfo{}
		}
		a.tested[d.Cert.Fingerprint] = d.Cert
		a.certMu.Unlock()
	}
	a.Log("", map[bool]string{true: "info", false: "warn"}[d.OK], "FTP connection test: "+map[bool]string{true: "all steps passed", false: d.Error}[d.OK])
	return d
}

// SaveFTP checks the sign-in, then saves the connection.
func (a *App) SaveFTP(ctx context.Context, in FTPInput) (string, error) {
	a.pairEditMu.Lock()
	defer a.pairEditMu.Unlock()
	prior, server, password, err := a.ftpInput(in)
	if err != nil {
		return "", err
	}
	testCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	c, err := ftps.New(testCtx, ftps.Options{Address: server.Address, User: server.Username, Password: password,
		TLS: dav.TLSOptions{Pin: server.PinnedSHA256, AllowExpired: server.AllowExpired}})
	if err != nil {
		return "", err
	}
	c.Close()

	profile := prior
	profile.Name = in.Name
	profile.FTP = server
	approved := ""
	if server.PinnedSHA256 != "" {
		record := prior.FTP.Pinned
		if server.PinnedSHA256 != prior.FTP.PinnedSHA256 || record == nil {
			record = a.approvalRecord(server.PinnedSHA256)
			approved = fmt.Sprintf("FTP certificate approved: %s, issued by %s, valid until %s, SHA-256 %s (reasons: %s)",
				record.Subject, record.Issuer, record.NotAfter.Local().Format("2 Jan 2006"), server.PinnedSHA256, strings.Join(record.Reasons, ", "))
		}
		profile.FTP.Pinned = record
	}
	if in.Password == nil || *in.Password == "" {
		password = "" // keep the saved password on settings-only edits
	}
	id, err := a.saveConnection(profile, prior, password)
	if err == nil {
		a.mu.Lock()
		delete(a.dated, id)
		a.mu.Unlock()
	}
	if err == nil && approved != "" {
		a.Log("", "warn", approved)
	}
	return id, err
}

// approvalRecord describes a certificate the user approved after a test.
func (a *App) approvalRecord(pin string) *config.PinnedCert {
	a.certMu.Lock()
	seen := a.tested[pin]
	a.certMu.Unlock()
	record := &config.PinnedCert{ApprovedAt: time.Now()}
	if seen != nil {
		record.Subject, record.Issuer, record.NotBefore, record.NotAfter = seen.Subject, seen.Issuer, seen.NotBefore, seen.NotAfter
		for _, p := range seen.Problems {
			record.Reasons = append(record.Reasons, p.Code)
		}
	}
	return record
}
