//go:build !windows

package dav

import (
	"net/http"
	"net/url"
)

// systemProxy follows HTTPS_PROXY and NO_PROXY.
func systemProxy(r *http.Request) (*url.URL, error) { return http.ProxyFromEnvironment(r) }
