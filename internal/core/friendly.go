package core

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"foldersync/internal/config"
	"foldersync/internal/dav"
	"foldersync/internal/ftps"
	"foldersync/internal/sshfs"

	"github.com/pkg/sftp"
)

// Friendly is an error in plain words. Detail keeps the original text.
type Friendly struct {
	Summary string // one sentence: what happened
	Action  string // what the user can do; may be empty
	Detail  string // err.Error()
	// Generic: FolderSync did not recognize the error, so Summary only
	// repeats Detail.
	Generic bool
}

// Text is Summary and Action joined by a space.
func (f Friendly) Text() string {
	if f.Summary == "" {
		return f.Action
	}
	if f.Action == "" {
		return f.Summary
	}
	return f.Summary + " " + f.Action
}

// Where says which folders an error is about, so messages can name them.
type Where struct {
	Remote string // the pair's remote folder, e.g. /follow-me/AI-Chrome; may be empty
	Local  string // the pair's local folder; may be empty
	Host   string // server host name; may be empty
}

func Describe(err error, w Where) Friendly {
	if err == nil {
		return Friendly{}
	}
	detail := err.Error()
	f := classifyFriendly(err, w)
	if f.Summary == "" {
		f.Summary = "Something went wrong: " + detail
		f.Generic = true
		if !strings.HasSuffix(f.Summary, ".") {
			f.Summary += "."
		}
	}
	f.Detail = detail
	return f
}

func classifyFriendly(err error, w Where) Friendly {
	if f := describePairError(err); f.Summary != "" {
		return f
	}
	if f := describeTrustError(err, w.Host); f.Summary != "" {
		return f
	}
	if f := describeRemoteError(err, w.Remote); f.Summary != "" {
		return f
	}
	if f := describeLocalError(err, w.Local, w.Remote); f.Summary != "" {
		return f
	}
	return describeConnectionError(err, w.Host)
}

func folder(p string) string {
	if p = strings.TrimPrefix(p, "/"); p != "" {
		return p
	}
	return "the remote folder"
}

func friendlyMessage(summary, action string) Friendly {
	return Friendly{Summary: summary, Action: action}
}

func describePairError(err error) Friendly {
	if errors.Is(err, ErrPairDisabled) {
		return friendlyMessage("This folder pair is inactive.", "Set it to Active to sync it.")
	}

	var deletions *MassDeleteError
	if errors.As(err, &deletions) {
		return friendlyMessage(
			fmt.Sprintf("FolderSync stopped before deleting %d of %d files, because that is more than the safety limit.", deletions.Deletes, deletions.Tracked),
			"Review the deletions, then sync again to allow them.",
		)
	}

	var space *OutOfSpaceError
	if errors.As(err, &space) {
		return friendlyMessage(
			fmt.Sprintf("The server is out of space: %s free in %s, and the next file needs %s.", sizeText(space.Free), folder(space.Dir), sizeText(space.Need)),
			"Free up space on the server, then sync again.",
		)
	}

	var reopen *sshfs.ReopenError
	if errors.As(err, &reopen) {
		return friendlyMessage(
			fmt.Sprintf("This server doesn't allow resuming an interrupted upload, so FolderSync couldn't continue %s.", path.Base(reopen.Path)),
			"FolderSync starts such files again from the beginning. If this keeps happening, ask the server's administrator whether your account may overwrite files.",
		)
	}
	return Friendly{}
}

func describeTrustError(err error, host string) Friendly {
	var key *sshfs.HostKeyError
	if errors.As(err, &key) {
		if key.Expected == "" {
			return friendlyMessage(
				"The SFTP server's identity hasn't been approved yet.",
				"Run Test connection and approve its fingerprint.",
			)
		}
		return friendlyMessage(
			"The SFTP server's identity changed since you approved it.",
			"If the server was reinstalled, run Test connection and approve the new fingerprint. Otherwise ask its administrator before you continue.",
		)
	}

	if errors.Is(err, dav.ErrPinMismatch) {
		return friendlyMessage(
			"The server presented a different certificate than the one you approved.",
			"If the certificate was renewed, run Test connection and approve the new one.",
		)
	}

	var date *dav.CertDateError
	if errors.As(err, &date) {
		day := date.Date.Local().Format("2 Jan 2006")
		if date.Expired {
			return friendlyMessage(
				fmt.Sprintf("The server's certificate expired on %s.", day),
				"Renew it on the server, then run Test connection.",
			)
		}
		return friendlyMessage(
			fmt.Sprintf("The server's certificate isn't valid until %s.", day),
			"Check the date and time on this computer and on the server.",
		)
	}
	return describeX509Error(err, host)
}

func describeX509Error(err error, host string) Friendly {
	var hostname x509.HostnameError
	if errors.As(err, &hostname) {
		if host == "" {
			host = "this server"
		}
		return friendlyMessage(
			fmt.Sprintf("The server's certificate is for a different name than %s.", host),
			"Check the server address, then run Test connection.",
		)
	}
	var e x509.UnknownAuthorityError
	if errors.As(err, &e) {
		if e.Cert != nil && (strings.Contains(strings.ToLower(e.Cert.Issuer.String()), "zscaler") ||
			strings.Contains(strings.ToLower(e.Cert.Subject.String()), "zscaler")) {
			return friendlyMessage(
				"The connection is being inspected by Zscaler, your company's network security, so the server's certificate is issued by Zscaler.",
				"Run Test connection and approve the certificate if you trust this network.",
			)
		}
		return friendlyMessage(
			"This computer doesn't trust the server's certificate.",
			"Run Test connection to review and approve it.",
		)
	}
	var invalid x509.CertificateInvalidError
	if errors.As(err, &invalid) {
		if invalid.Reason == x509.Expired {
			return friendlyMessage("The server's certificate has expired or isn't valid yet.", "Run Test connection to see its dates.")
		}
		return friendlyMessage("The server's certificate isn't valid.", "Run Test connection for details.")
	}
	return Friendly{}
}

// The ssh package has no error type for a rejected sign-in.
func sshSignInRejected(err error) bool {
	return strings.Contains(err.Error(), "ssh: unable to authenticate")
}

func describeRemoteError(err error, remote string) Friendly {
	if sshSignInRejected(err) {
		return friendlyMessage(
			"The SFTP server rejected the sign-in.",
			"Check the user name and password or key under Connections.",
		)
	}
	var status *dav.StatusError
	if errors.As(err, &status) {
		return describeDAVStatus(status, remote)
	}
	if errors.Is(err, dav.ErrNotFound) {
		return remoteNotFound(remote)
	}
	if f := describeFTPReply(err, remote); f.Summary != "" {
		return f
	}
	var sftpStatus *sftp.StatusError
	if errors.As(err, &sftpStatus) {
		switch sftpStatus.FxCode() {
		case sftp.ErrSSHFxPermissionDenied:
			return remotePermissionDenied()
		case sftp.ErrSSHFxNoSuchFile:
			return remoteNotFound(remote)
		case sftp.ErrSSHFxFailure:
			return friendlyMessage(
				"The server refused the request without giving a reason.",
				"Check free space and permissions on the server.",
			)
		}
	}
	return Friendly{}
}

const (
	checkRemotePermission = "Check that your account has permission to use this folder."
	freeServerSpace       = "Free up space on the server, then sync again."
	retryAutomatically    = "FolderSync tries again automatically."
)

// describeFTPReply puts the FTP reply codes users meet into plain words.
func describeFTPReply(err error, remote string) Friendly {
	switch ftps.Code(err) {
	case 0:
		return Friendly{}
	case 530:
		return friendlyMessage("The FTP server rejected the sign-in.", "Check the user name and password under Connections.")
	case 421:
		return friendlyMessage("The FTP server closed the connection. It may be restarting, or it allows fewer simultaneous connections than FolderSync used.", retryAutomatically+" If this keeps happening, lower the simultaneous uploads and downloads of the pair.")
	case 425, 522:
		return friendlyMessage("The FTP server refused the encrypted data connection.",
			"Run Test connection under Connections for details. The server may require TLS session reuse, which needs TLS 1.3 or TLS session tickets on the server, or a firewall blocks its passive ports.")
	case 426:
		return friendlyMessage("The FTP server stopped a transfer before it finished.", retryAutomatically)
	case 450, 451:
		return friendlyMessage("The FTP server couldn't complete the request right now.", retryAutomatically)
	case 452, 552:
		return friendlyMessage("The FTP server is out of space or over the account's quota.", freeServerSpace)
	case 553:
		return friendlyMessage("The FTP server doesn't accept this file name or location.", checkRemotePermission)
	case 550:
		return friendlyMessage(fmt.Sprintf("The FTP server refused access to %s, or it doesn't exist.", folder(remote)), checkRemotePermission)
	}
	return Friendly{}
}

func remoteNotFound(p string) Friendly {
	return friendlyMessage(
		fmt.Sprintf("FolderSync couldn't find %s on the server.", folder(p)),
		"Check that the folder exists, or edit the pair to point at its new location.",
	)
}

func remotePermissionDenied() Friendly {
	return friendlyMessage("The server refused access.", checkRemotePermission)
}

func describeDAVStatus(e *dav.StatusError, remote string) Friendly {
	name := folder(e.Path)
	switch e.Code {
	case 401:
		return friendlyMessage("The server rejected the sign-in.", "Check the user name and password under Connections.")
	case 403:
		return friendlyMessage(fmt.Sprintf("The server refused access to %s.", name), checkRemotePermission)
	case 404:
		return remoteNotFound(e.Path)
	case 405:
		if e.Method == "PROPFIND" {
			if path.Clean(e.Path) == path.Clean(remote) {
				name = folder(remote)
			}
			return friendlyMessage(
				fmt.Sprintf("The server refused to list %s. It may be unavailable, the folder may have been moved or renamed, or something between you and the server may be blocking it.", name),
				"Check that the folder exists and that Test connection passes.",
			)
		}
		return friendlyMessage(fmt.Sprintf("The server refused this operation on %s.", name), "Check that Test connection passes.")
	case 408, 429:
		return friendlyMessage("The server is busy and didn't answer in time.", retryAutomatically)
	case 423:
		return friendlyMessage(fmt.Sprintf("The server reports that %s is locked.", name), "Close it wherever it is open, then sync again.")
	case 507:
		return friendlyMessage("The server is out of space or your storage quota is full.", freeServerSpace)
	default:
		if e.Code >= 500 && e.Code <= 599 {
			return friendlyMessage(fmt.Sprintf("The server is unavailable right now (HTTP %d).", e.Code), retryAutomatically)
		}
		return friendlyMessage(fmt.Sprintf("The server answered with an error (HTTP %d) for %s.", e.Code, name), "")
	}
}

func describeLocalError(err error, local, remote string) Friendly {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) && isLocalPath(pathErr.Path, local) {
		return describeLocalPath(pathErr.Err, pathErr.Path, local)
	}
	var linkErr *os.LinkError
	if errors.As(err, &linkErr) {
		p := linkErr.New
		if p == "" {
			p = linkErr.Old
		}
		return describeLocalPath(linkErr.Err, p, local)
	}
	if errors.Is(err, os.ErrPermission) {
		return remotePermissionDenied()
	}
	if errors.Is(err, os.ErrNotExist) {
		if errors.As(err, &pathErr) {
			remote = pathErr.Path
		}
		return remoteNotFound(remote)
	}
	return Friendly{}
}

// isLocalPath tells this computer's paths from server paths; the SFTP
// library reports server errors as os errors too.
func isLocalPath(p, local string) bool {
	return filepath.VolumeName(p) != "" || (local != "" && strings.HasPrefix(p, local))
}

func describeLocalPath(err error, p, local string) Friendly {
	if p == "" {
		p = local
	}
	if p == "" {
		p = "this folder"
	}
	if f, ok := describeShareError(err, p); ok {
		return f
	}
	switch {
	case friendlyErrnoIs(err, 32, 33):
		return friendlyMessage(fmt.Sprintf("%s is in use by another program.", p), "Close it, then sync again.")
	case friendlyErrnoIs(err, syscall.ENOSPC, 112, 39):
		return friendlyMessage("This computer's disk is full.", "Free up space, then sync again.")
	case friendlyErrnoIs(err, 206):
		return friendlyMessage(fmt.Sprintf("The path %s is too long for Windows.", p), "Use a shorter folder or file name.")
	case friendlyErrnoIs(err, 5), errors.Is(err, os.ErrPermission):
		return friendlyMessage(
			fmt.Sprintf("FolderSync isn't allowed to use %s on this computer.", p),
			"Check the file's permissions, or whether it is read-only.",
		)
	case errors.Is(err, os.ErrNotExist):
		return friendlyMessage(
			fmt.Sprintf("%s doesn't exist on this computer.", p),
			"Check that the folder is still there, or edit the pair.",
		)
	}
	return Friendly{}
}

func friendlyErrnoIs(err error, codes ...syscall.Errno) bool {
	for _, code := range codes {
		if errors.Is(err, code) {
			return true
		}
	}
	return false
}

func friendlyTimeout(err error) bool {
	var netErr net.Error
	return friendlyErrnoIs(err, syscall.ETIMEDOUT, 10060) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, os.ErrDeadlineExceeded) ||
		(errors.As(err, &netErr) && netErr.Timeout())
}

func describeConnectionError(err error, host string) Friendly {
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return friendlyMessage(
			fmt.Sprintf("The server name %s couldn't be found.", dns.Name),
			"Check the server address and your internet connection.",
		)
	}
	if friendlyErrnoIs(err, syscall.ECONNREFUSED, 10061) {
		if host == "" {
			host = "the server"
		}
		return friendlyMessage(
			fmt.Sprintf("The server at %s refused the connection.", host),
			"Check the address and port. The server may still be starting.",
		)
	}
	if friendlyTimeout(err) {
		return friendlyMessage(
			"The server didn't answer in time.",
			"Check your internet connection. FolderSync tries again automatically.",
		)
	}
	if friendlyErrnoIs(err, syscall.ENETUNREACH, syscall.EHOSTUNREACH, 10051, 10065) {
		return friendlyMessage("This computer has no network route to the server.", "Check your network connection.")
	}
	if errors.Is(err, sftp.ErrSSHFxConnectionLost) || errors.Is(err, sftp.ErrSSHFxNoConnection) || isConnectionFailure(err) {
		return friendlyMessage("The connection to the server dropped.", "FolderSync reconnects and tries again automatically.")
	}
	var alert tls.AlertError
	var header tls.RecordHeaderError
	if errors.As(err, &alert) || errors.As(err, &header) {
		return friendlyMessage("The secure connection to the server failed.", "Run Test connection for details.")
	}
	return Friendly{}
}

// LogLine is the text for the activity log: the plain description, then
// the original error so nothing technical is lost.
func (f Friendly) LogLine() string {
	if f.Generic {
		return f.Summary
	}
	return f.Text() + " (details: " + f.Detail + ")"
}

// where names the folders and server of a pair for error messages.
func (a *App) where(cfg config.Config, pair config.Pair) Where {
	w := Where{Remote: pair.Remote, Local: pair.Local}
	if profile, ok := findConnection(cfg, pair.Protocol(), pair.ConnectionID); ok {
		if u, err := url.Parse(profile.WebDAV.URL); err == nil && u.Hostname() != "" {
			w.Host = u.Hostname()
		} else if host, _, err := net.SplitHostPort(profile.SFTP.Address); err == nil {
			w.Host = host
		} else if host, _, err := net.SplitHostPort(profile.FTP.Address); err == nil {
			w.Host = host
		}
	}
	return w
}

// logError writes a run error to the activity log in plain words.
func (a *App) logError(cfg config.Config, pair config.Pair, err error) {
	a.Log(pair.Name, "error", Describe(err, a.where(cfg, pair)).LogLine())
}
