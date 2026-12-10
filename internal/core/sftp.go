package core

import (
	"context"
	"errors"
	"net"
	"strings"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/sshfs"
)

type SFTPView struct {
	config.SFTPServer
	HasPassword bool `json:"hasPassword"`
}

type SFTPInput struct {
	ConnectionID string `json:"connectionId"`
	Name         string `json:"name"`
	config.SFTPServer
	Password *string `json:"password"`
}

type SFTPDiagnosis struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	// Detail is the original error when Error was put in plain words.
	Detail      string `json:"detail,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	// Resume is "on", "off" or "" when the test could not tell.
	Resume     string `json:"resume,omitempty"`
	ResumeText string `json:"resumeText,omitempty"`
}

func (a *App) SFTPSettings() SFTPView {
	view, _ := a.SFTPSettingsFor("")
	return view
}

func (a *App) SFTPSettingsFor(id string) (SFTPView, error) {
	profile, err := connectionInput(a.cfg.Get(), config.ProtocolSFTP, id)
	if err != nil {
		return SFTPView{}, err
	}
	if profile.SFTP.Address == "" {
		return SFTPView{}, nil
	}
	pass, _ := a.connectionPassword(profile)
	return SFTPView{profile.SFTP, pass != ""}, nil
}

func (a *App) sftpClient(ctx context.Context, profile config.Connection) (*sshfs.Client, error) {
	server := profile.SFTP
	if server.Address == "" || !sshfs.ValidFingerprint(server.Fingerprint) {
		return nil, errors.New("set up the SFTP connection and verify its host fingerprint first")
	}
	pass, err := a.connectionPassword(profile)
	if err != nil {
		return nil, err
	}
	if pass == "" {
		return nil, errors.New("no SFTP password is saved for this connection")
	}
	return sshfs.New(ctx, server.Address, server.Username, pass, server.Fingerprint)
}

func (a *App) sftpInput(input SFTPInput) (config.SFTPServer, string, error) {
	server := input.SFTPServer
	address, err := sshfs.Address(server.Address)
	if err != nil {
		return server, "", err
	}
	server.Address = address
	server.Username = strings.TrimSpace(server.Username)
	server.Fingerprint = strings.TrimSpace(server.Fingerprint)
	if server.Username == "" {
		return server, "", errors.New("enter the SFTP user name")
	}
	if err := checkLimit(server.LimitKBps); err != nil {
		return server, "", err
	}
	if server.Fingerprint != "" && !sshfs.ValidFingerprint(server.Fingerprint) {
		return server, "", errors.New("enter the verified SHA-256 host fingerprint in OpenSSH or WinSCP format")
	}
	if input.Password != nil && *input.Password != "" {
		return server, *input.Password, nil
	}
	if server.Fingerprint == "" {
		return server, "", nil
	}
	prior, err := connectionInput(a.cfg.Get(), config.ProtocolSFTP, input.ConnectionID)
	if err != nil {
		return server, "", err
	}
	profile := prior
	profile.SFTP = server
	if prior.ID == NewConnectionID || connectionTarget(profile) != connectionTarget(prior) {
		return server, "", errors.New("enter the SFTP password for this host and user")
	}
	pass, err := a.connectionPassword(prior)
	if err != nil {
		return server, "", err
	}
	if pass == "" {
		return server, "", errors.New("enter the SFTP password for this host and user")
	}
	return server, pass, nil
}

func (a *App) TestSFTP(ctx context.Context, input SFTPInput) SFTPDiagnosis {
	server, pass, err := a.sftpInput(input)
	if err != nil {
		return SFTPDiagnosis{Error: err.Error()}
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	c, err := sshfs.New(ctx, server.Address, server.Username, pass, server.Fingerprint)
	if err != nil {
		host, _, _ := net.SplitHostPort(server.Address)
		f := Describe(err, Where{Host: host})
		result := SFTPDiagnosis{Error: f.Text(), Detail: f.Detail}
		if f.Generic {
			result = SFTPDiagnosis{Error: err.Error()}
		}
		var key *sshfs.HostKeyError
		if errors.As(err, &key) {
			result.Fingerprint = key.Offered
		}
		return result
	}
	result := SFTPDiagnosis{OK: true, Fingerprint: server.Fingerprint}
	result.Resume, result.ResumeText = a.noteResumeProbe(input.ConnectionID, server, c.ProbeUploadResume())
	c.Close()
	return result
}

func (a *App) SetSFTP(ctx context.Context, input SFTPInput) error {
	_, err := a.SaveSFTPConnection(ctx, input)
	return err
}

func (a *App) SaveSFTPConnection(ctx context.Context, input SFTPInput) (string, error) {
	a.pairEditMu.Lock()
	defer a.pairEditMu.Unlock()
	prior, err := connectionInput(a.cfg.Get(), config.ProtocolSFTP, input.ConnectionID)
	if err != nil {
		return "", err
	}
	server, password, err := a.sftpInput(input)
	if err != nil {
		return "", err
	}
	if !sshfs.ValidFingerprint(server.Fingerprint) {
		return "", errors.New("test the connection and enter the verified host fingerprint before saving")
	}
	testCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	c, err := sshfs.New(testCtx, server.Address, server.Username, password, server.Fingerprint)
	if err != nil {
		return "", err
	}
	c.Close()

	profile := prior
	if profile.ID != "" {
		profile.Name = input.Name
	}
	profile.SFTP = server
	profile.SFTP.NoUploadResume = prior.SFTP.NoUploadResume && connectionTarget(profile) == connectionTarget(prior)
	if input.Password == nil || *input.Password == "" {
		password = ""
	}
	return a.saveConnection(profile, prior, password)
}
