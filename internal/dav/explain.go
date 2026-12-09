package dav

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"runtime"
	"syscall"
)

// ExplainedError carries a plain description and keeps the original error.
type ExplainedError struct {
	Msg string
	Err error
}

func (e *ExplainedError) Error() string { return e.Msg + " [" + e.Err.Error() + "]" }
func (e *ExplainedError) Unwrap() error { return e.Err }

// Explain says in plain words which stage of a connection failed. The
// original error text stays attached, so nothing is hidden.
func Explain(err error, host string) error {
	if err == nil {
		return nil
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	var ee *ExplainedError
	var de *CertDateError
	if errors.As(err, &ee) || errors.As(err, &de) || errors.Is(err, ErrPinMismatch) || errors.Is(err, context.Canceled) {
		return err
	}
	wrap := func(f string, a ...any) error { return &ExplainedError{fmt.Sprintf(f, a...), err} }

	var ci x509.CertificateInvalidError
	var hn x509.HostnameError
	var ua x509.UnknownAuthorityError
	switch {
	case errors.As(err, &ci) && ci.Reason == x509.Expired:
		return wrap("TLS: the server certificate has expired or is not valid yet. Run Test connection to see its dates")
	case errors.As(err, &hn):
		return wrap("TLS: the server certificate is issued for another host name than %s. Run Test connection for details", host)
	case errors.As(err, &ua):
		return wrap("TLS: this machine does not trust the issuer of the server certificate. Run Test connection to review and approve it")
	case errors.As(err, &ci):
		return wrap("TLS: the server certificate is not valid")
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return wrap("DNS: the name %s does not resolve to an address", dns.Name)
	}
	switch netKind(err) {
	case "blocked":
		return wrap("TCP: this machine refused to let FolderSync open a connection to %s. The request never left this computer, so the server is not the cause. Security software or a firewall rule that blocks this program is the usual reason", host)
	case "refused":
		return wrap("TCP: %s refused the connection. Nothing listens on that port, or a firewall rejects it", host)
	case "unreachable":
		return wrap("TCP: no network route to %s", host)
	case "timeout":
		return wrap("TCP: no answer from %s (timeout). The address or port is wrong, or a firewall or router drops the traffic", host)
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return wrap("no answer from %s in time (timeout)", host)
	}
	return err
}

// netKind classifies an operating system socket error.
func netKind(err error) string {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "timeout"
	}
	var en syscall.Errno
	if !errors.As(err, &en) {
		return ""
	}
	return classifyErrno(runtime.GOOS, uintptr(en))
}

// classifyErrno maps a socket error number to a kind, per operating system.
func classifyErrno(goos string, n uintptr) string {
	if goos == "windows" {
		switch n {
		case 10013: // WSAEACCES
			return "blocked"
		case 10061: // WSAECONNREFUSED
			return "refused"
		case 10060: // WSAETIMEDOUT
			return "timeout"
		case 10051, 10065: // WSAENETUNREACH, WSAEHOSTUNREACH
			return "unreachable"
		}
		return ""
	}
	switch syscall.Errno(n) {
	case syscall.EACCES, syscall.EPERM:
		return "blocked"
	case syscall.ECONNREFUSED:
		return "refused"
	case syscall.ETIMEDOUT:
		return "timeout"
	case syscall.ENETUNREACH, syscall.EHOSTUNREACH:
		return "unreachable"
	}
	return ""
}
