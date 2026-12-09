package core

import (
	"errors"
	"net"
	"strconv"
	"strings"

	"foldersync/internal/config"
	"foldersync/internal/dav"
	"foldersync/internal/secret"
)

// The proxy password belongs to one proxy of one connection, so a changed
// proxy never receives the password of the previous one.
func proxyScope(profile config.Connection) string {
	s := profile.WebDAV.Proxy
	return "proxy\x00" + profile.ID + "\x00" + profile.Protocol + "\x00" + s.Host + "\x00" + strconv.Itoa(s.Port) + "\x00" + s.Username
}

func davProxy(s config.ProxySettings, pass string) *dav.Proxy {
	switch s.Mode {
	case config.ProxySystem:
		return &dav.Proxy{System: true}
	case config.ProxyManual:
		return &dav.Proxy{Host: s.Host, Port: s.Port, User: s.Username, Pass: pass}
	}
	return nil
}

func proxyPassword(dir string, profile config.Connection) (string, error) {
	if s := profile.WebDAV.Proxy; s.Mode != config.ProxyManual || s.Username == "" {
		return "", nil
	}
	return secret.LoadConnection(dir, proxyScope(profile))
}

func webdavProxy(dir string, profile config.Connection) (*dav.Proxy, error) {
	pass, err := proxyPassword(dir, profile)
	if err != nil {
		return nil, err
	}
	return davProxy(profile.WebDAV.Proxy, pass), nil
}

// WebDAVProxy is the saved proxy of the default WebDAV connection, for the
// command-line connection test.
func WebDAVProxy(dir string, cfg config.Config) (*dav.Proxy, error) {
	return webdavProxy(dir, defaultConnection(cfg, config.ProtocolWebDAV))
}

// cleanProxy checks the proxy part of the connection form.
func cleanProxy(in config.ProxySettings) (config.ProxySettings, error) {
	switch in.Mode {
	case "", config.ProxySystem:
		return config.ProxySettings{Mode: in.Mode}, nil
	case config.ProxyManual:
	default:
		return config.ProxySettings{}, errors.New("unknown proxy setting " + in.Mode)
	}
	host := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(in.Host), "http://"), "/")
	if host == "" || strings.ContainsAny(host, "/ ") {
		return config.ProxySettings{}, errors.New("enter the host name of the HTTP proxy, without http:// or a path")
	}
	if strings.Contains(host, ":") && net.ParseIP(host) == nil {
		return config.ProxySettings{}, errors.New("enter the proxy port in the Port field")
	}
	if in.Port < 1 || in.Port > 65535 {
		return config.ProxySettings{}, errors.New("enter a proxy port from 1 to 65535")
	}
	return config.ProxySettings{Mode: config.ProxyManual, Host: host, Port: in.Port, Username: strings.TrimSpace(in.Username)}, nil
}

// inputProxy is the proxy the connection form describes. An empty proxy
// password keeps the stored one while the proxy host, port and user name
// are unchanged, so it never goes to another proxy.
func (a *App) inputProxy(in ServerInput) (*dav.Proxy, error) {
	s, err := cleanProxy(in.Proxy)
	if err != nil {
		return nil, err
	}
	if in.ProxyPassword != nil && *in.ProxyPassword != "" {
		return davProxy(s, *in.ProxyPassword), nil
	}
	profile, err := connectionInput(a.cfg.Get(), config.ProtocolWebDAV, in.ConnectionID)
	if err != nil {
		return nil, err
	}
	pass := ""
	if s.Username != "" && s == profile.WebDAV.Proxy {
		if pass, err = proxyPassword(a.Dir, profile); err != nil {
			return nil, err
		}
	}
	return davProxy(s, pass), nil
}

// storeProxyPassword keeps the proxy password of a saved connection and
// removes it when the connection no longer needs one.
func storeProxyPassword(dir string, profile config.Connection, proxy *dav.Proxy) error {
	pass := ""
	if proxy != nil && proxy.User != "" {
		pass = proxy.Pass
	}
	return secret.SaveConnection(dir, proxyScope(profile), pass)
}

// dropOldProxyPassword removes the password of the proxy a saved
// connection no longer uses.
func (a *App) dropOldProxyPassword(prior, profile config.Connection) {
	if prior.ID == NewConnectionID || prior.WebDAV.Proxy == profile.WebDAV.Proxy {
		return
	}
	prior.ID = profile.ID
	if err := secret.SaveConnection(a.Dir, proxyScope(prior), ""); err != nil {
		a.Log("", "warn", "could not remove the old proxy password: "+err.Error())
	}
}

// undoProxyPassword removes the password stored for a save that failed,
// unless the saved connection already uses that proxy.
func undoProxyPassword(dir string, prior, profile config.Connection) {
	if prior.ID != NewConnectionID && prior.WebDAV.Proxy == profile.WebDAV.Proxy {
		return
	}
	secret.SaveConnection(dir, proxyScope(profile), "")
}
