package dav

import (
	"net"
	"net/http"
	"net/url"

	"golang.org/x/sys/windows/registry"
)

// systemProxy follows the proxy in Internet Options of the current user.
// Automatic configuration scripts (PAC) are not read.
func systemProxy(r *http.Request) (*url.URL, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.QUERY_VALUE)
	if err != nil {
		return nil, nil
	}
	defer k.Close()
	if on, _, err := k.GetIntegerValue("ProxyEnable"); err != nil || on == 0 {
		return nil, nil
	}
	server, _, _ := k.GetStringValue("ProxyServer")
	override, _, _ := k.GetStringValue("ProxyOverride")
	host := r.URL.Host
	if r.URL.Port() == "" {
		host = net.JoinHostPort(r.URL.Hostname(), "443")
	}
	if hostport := winProxyFor(server, override, host); hostport != "" {
		return &url.URL{Scheme: "http", Host: hostport}, nil
	}
	return nil, nil
}
