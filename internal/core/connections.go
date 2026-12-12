package core

import (
	"errors"
	"slices"
	"strings"

	"foldersync/internal/config"
	"foldersync/internal/secret"
)

const NewConnectionID = "new"

type ConnectionSummary struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	Address  string `json:"address"`
}

func defaultConnection(cfg config.Config, protocol string) config.Connection {
	if protocol == config.ProtocolSFTP {
		return config.Connection{Name: "Default SFTP", Protocol: protocol, SFTP: cfg.SFTP}
	}
	return config.Connection{Name: "Default WebDAV", Protocol: protocol, WebDAV: cfg.Server}
}

func findConnection(cfg config.Config, protocol, id string) (config.Connection, bool) {
	if !config.KnownProtocol(protocol) {
		return config.Connection{}, false
	}
	if id == "" && (protocol == config.ProtocolFTP || protocol == config.ProtocolNetwork) {
		return config.Connection{}, false // only named connections
	}
	if id == "" {
		return defaultConnection(cfg, protocol), true
	}
	for _, profile := range cfg.Connections {
		if profile.ID == id && profile.Protocol == protocol {
			return profile, true
		}
	}
	return config.Connection{}, false
}

func connectionInput(cfg config.Config, protocol, id string) (config.Connection, error) {
	if id == NewConnectionID {
		return config.Connection{ID: id, Protocol: protocol}, nil
	}
	profile, ok := findConnection(cfg, protocol, id)
	if !ok {
		return config.Connection{}, errors.New("the saved connection was not found for this transfer protocol")
	}
	return profile, nil
}

func (p ConnectionSummary) Label() string {
	if p.Address == "" {
		return p.Name
	}
	return p.Name + " (" + p.Address + ")"
}

func summarizeConnection(profile config.Connection) ConnectionSummary {
	return ConnectionSummary{profile.ID, profile.Name, profile.Protocol, connectionAddress(profile)}
}

func summarizeConnections(cfg config.Config) []ConnectionSummary {
	items := []ConnectionSummary{
		summarizeConnection(defaultConnection(cfg, config.ProtocolWebDAV)),
		summarizeConnection(defaultConnection(cfg, config.ProtocolSFTP)),
	}
	for _, profile := range cfg.Connections {
		items = append(items, summarizeConnection(profile))
	}
	return items
}

func (a *App) ConnectionSummaries() []ConnectionSummary {
	return summarizeConnections(a.cfg.Get())
}

func connectionAddress(profile config.Connection) string {
	switch profile.Protocol {
	case config.ProtocolSFTP:
		return profile.SFTP.Address
	case config.ProtocolFTP:
		return profile.FTP.Address
	case config.ProtocolNetwork:
		return profile.Network.Path
	}
	return profile.WebDAV.URL
}

func connectionTarget(profile config.Connection) string {
	switch profile.Protocol {
	case config.ProtocolSFTP:
		return profile.SFTP.Address + "\x00" + profile.SFTP.Username
	case config.ProtocolFTP:
		return profile.FTP.Address + "\x00" + profile.FTP.Username
	case config.ProtocolNetwork:
		return profile.Network.Path
	}
	return profile.WebDAV.URL + "\x00" + profile.WebDAV.Username
}

func connectionScope(profile config.Connection) string {
	return profile.ID + "\x00" + profile.Protocol + "\x00" + connectionTarget(profile)
}

func (a *App) connectionPassword(profile config.Connection) (string, error) {
	if profile.ID != "" {
		return secret.LoadConnection(a.Dir, connectionScope(profile))
	}
	if profile.Protocol == config.ProtocolSFTP {
		return secret.LoadSFTP(a.Dir, connectionTarget(profile))
	}
	return secret.Load(a.Dir)
}

func (a *App) storeConnectionPassword(profile config.Connection, password string) error {
	if profile.ID != "" {
		return secret.SaveConnection(a.Dir, connectionScope(profile), password)
	}
	if profile.Protocol == config.ProtocolSFTP {
		return secret.SaveSFTP(a.Dir, connectionTarget(profile), password)
	}
	return secret.Save(a.Dir, password)
}

// saveConnection commits a profile after the caller validates it. The caller
// holds pairEditMu so pairing and endpoint changes cannot interleave.
func (a *App) saveConnection(profile, prior config.Connection, password string) (string, error) {
	if profile.ID != "" {
		profile.Name = strings.TrimSpace(profile.Name)
		if profile.Name == "" {
			return "", errors.New("enter a name for the connection")
		}
		if profile.ID == NewConnectionID {
			profile.ID = config.NewID()
		}
	}
	targetChanged := connectionAddress(prior) != "" && connectionTarget(profile) != connectionTarget(prior)
	var oldPairs []string
	if targetChanged {
		for _, pair := range a.cfg.Get().Pairs {
			if pair.Protocol() == profile.Protocol && pair.ConnectionID == profile.ID {
				defer a.freeze(pair.ID)()
				oldPairs = append(oldPairs, pair.ID)
			}
		}
	}
	if password != "" {
		if err := a.storeConnectionPassword(profile, password); err != nil {
			return "", err
		}
	}
	if err := a.cfg.Update(func(cfg *config.Config) error {
		if profile.ID == "" {
			if profile.Protocol == config.ProtocolSFTP {
				cfg.SFTP = profile.SFTP
			} else {
				cfg.Server = profile.WebDAV
			}
		} else if i := slices.IndexFunc(cfg.Connections, func(p config.Connection) bool { return p.ID == profile.ID }); i >= 0 {
			cfg.Connections[i] = profile
		} else {
			cfg.Connections = append(cfg.Connections, profile)
		}
		if targetChanged {
			for i := range cfg.Pairs {
				pair := &cfg.Pairs[i]
				if pair.Protocol() == profile.Protocol && pair.ConnectionID == profile.ID {
					pair.ID = config.NewID()
					pair.AutoSync, pair.AutoDeletes = false, false
				}
			}
		}
		return nil
	}); err != nil {
		return "", err
	}
	for _, id := range oldPairs {
		if err := a.db.DropPair(id); err != nil {
			a.Log("", "warn", "could not remove inactive sync history: "+err.Error())
		}
		a.mu.Lock()
		delete(a.status, id)
		a.mu.Unlock()
	}
	if len(oldPairs) > 0 {
		a.Log("", "info", profile.Name+" changed host or user; affected pairs will compare from scratch and automatic sync is off")
	}
	a.limiters(profile)
	a.Log("", "info", profile.Name+" connection saved")
	a.connectionSavedAuth(prior, profile)
	return profile.ID, nil
}
