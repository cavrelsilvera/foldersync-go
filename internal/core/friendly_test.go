package core

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pkg/sftp"

	"foldersync/internal/dav"
	"foldersync/internal/sshfs"
)

func TestDescribeErrorsInPlainWords(t *testing.T) {
	w := Where{Remote: "/follow-me/AI-Chrome", Local: `C:\Users\me\FolderSync\Chrome`, Host: "dsm.example.com"}
	zscaler := &x509.Certificate{Issuer: pkix.Name{CommonName: "Zscaler Intermediate Root CA (zscalertwo.net)", Organization: []string{"Zscaler Inc."}}}
	refused := &url.Error{Op: "Propfind", URL: "https://dsm.example.com:5006/follow-me/AI-Chrome",
		Err: &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}}
	if runtime.GOOS == "windows" {
		refused.Err.(*net.OpError).Err = os.NewSyscallError("connectex", syscall.Errno(10061))
	}
	cases := []struct {
		name    string
		err     error
		summary string // must appear in Summary
		action  string // must appear in Action
		windows bool   // the error value exists only on Windows
	}{
		{"405 on the pair folder", fmt.Errorf("cannot open remote folder /follow-me/AI-Chrome: %w",
			&dav.StatusError{Method: "PROPFIND", Path: "/follow-me/AI-Chrome", Code: 405}),
			"The server refused to list follow-me/AI-Chrome. It may be unavailable, the folder may have been moved or renamed, or something between you and the server may be blocking it.",
			"Check that the folder exists and that Test connection passes.", false},
		{"upload resume refused", fmt.Errorf("upload: %w", &sshfs.ReopenError{Path: "/save/.fsync-resume-abc", Err: os.ErrPermission}),
			"doesn't allow resuming an interrupted upload", "beginning", false},
		{"WebDAV sign-in", &dav.StatusError{Method: "PROPFIND", Path: "/", Code: 401}, "rejected the sign-in", "user name and password", false},
		{"SFTP sign-in", errors.New("ssh: handshake failed: ssh: unable to authenticate, attempted methods [none password], no supported methods remain"),
			"SFTP server rejected the sign-in", "password or key", false},
		{"SFTP host key changed", &sshfs.HostKeyError{Offered: "SHA256:new", Expected: "SHA256:old"}, "identity changed", "approve the new fingerprint", false},
		{"host not found", &url.Error{Op: "Get", URL: "https://nas", Err: &net.DNSError{Err: "no such host", Name: "nas.example.com", IsNotFound: true}},
			"nas.example.com couldn't be found", "server address", false},
		{"connection refused", refused, "dsm.example.com refused the connection", "may still be starting", false},
		{"timeout", fmt.Errorf("list: %w", context.DeadlineExceeded), "didn't answer in time", "tries again automatically", false},
		{"Zscaler certificate", &url.Error{Op: "Get", URL: "https://nas", Err: x509.UnknownAuthorityError{Cert: zscaler}},
			"inspected by Zscaler", "approve the certificate", false},
		{"untrusted certificate", x509.UnknownAuthorityError{}, "doesn't trust the server's certificate", "approve", false},
		{"wrong host name", x509.HostnameError{Certificate: &x509.Certificate{}, Host: "dsm.example.com"}, "different name than dsm.example.com", "server address", false},
		{"expired certificate", x509.CertificateInvalidError{Reason: x509.Expired}, "expired or isn't valid yet", "dates", false},
		{"approved certificate expired", &dav.CertDateError{Expired: true, Date: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}, "expired on 18 Dec 2026", "Renew", false},
		{"certificate changed", fmt.Errorf("connect: %w", dav.ErrPinMismatch), "different certificate", "approve the new one", false},
		{"TLS alert", fmt.Errorf("handshake: %w", tls.AlertError(40)), "secure connection", "Test connection", false},
		{"connection dropped", fmt.Errorf("upload a.7z: %w", io.ErrUnexpectedEOF), "connection to the server dropped", "reconnects", false},
		{"server out of space", &OutOfSpaceError{Dir: "/save", Free: 1 << 20, Need: 12 << 30}, "out of space: 1.0 MiB free in save", "Free up space", false},
		{"quota full", &dav.StatusError{Method: "PUT", Path: "/follow-me/a.zip", Code: 507}, "storage quota", "Free up space", false},
		{"server error", &dav.StatusError{Method: "GET", Path: "/a", Code: 503}, "unavailable right now (HTTP 503)", "automatically", false},
		{"server permission", &dav.StatusError{Method: "PUT", Path: "/follow-me/AI-Chrome/a.txt", Code: 403}, "refused access to follow-me/AI-Chrome/a.txt", "permission", false},
		{"SFTP permission", fmt.Errorf("rename /save/a: %w", os.ErrPermission), "The server refused access.", "permission", false},
		{"SFTP status", &sftp.StatusError{Code: uint32(sftp.ErrSSHFxNoSuchFile)}, "couldn't find follow-me/AI-Chrome on the server.", "new location", false},
		{"remote folder missing", fmt.Errorf("stat: %w", dav.ErrNotFound), "couldn't find", "exists", false},
		{"mass delete", &MassDeleteError{Deletes: 40, Tracked: 50}, "before deleting 40 of 50 files", "Review the deletions", false},
		{"inactive pair", ErrPairDisabled, "inactive", "Active", false},
		{"local file in use", &os.PathError{Op: "open", Path: `C:\Users\me\FolderSync\Chrome\book.xlsx`, Err: syscall.Errno(32)},
			`book.xlsx is in use by another program`, "Close it", true},
		{"local disk full", &os.PathError{Op: "write", Path: `C:\Users\me\FolderSync\Chrome\a.iso`, Err: syscall.Errno(112)}, "disk is full", "Free up space", true},
		{"path too long", &os.PathError{Op: "open", Path: `C:\Users\me\FolderSync\Chrome\deep`, Err: syscall.Errno(206)}, "too long for Windows", "shorter", true},
		{"local permission", &os.PathError{Op: "open", Path: `C:\Users\me\FolderSync\Chrome\locked.txt`, Err: syscall.Errno(5)}, "isn't allowed to use", "read-only", true},
	}
	for _, c := range cases {
		if c.windows && runtime.GOOS != "windows" {
			continue
		}
		f := Describe(c.err, w)
		if !strings.Contains(f.Summary, c.summary) || !strings.Contains(f.Action, c.action) || f.Generic {
			t.Errorf("%s:\n got %q / %q\nwant %q / %q", c.name, f.Summary, f.Action, c.summary, c.action)
		}
		if f.Detail != c.err.Error() {
			t.Errorf("%s: detail %q dropped the original text", c.name, f.Detail)
		}
		if strings.Contains(f.Text(), "!") || strings.Contains(f.Summary, "PROPFIND") {
			t.Errorf("%s: wording %q", c.name, f.Text())
		}
	}

	unknown := Describe(errors.New("the frobnicator jammed"), w)
	if !unknown.Generic || unknown.Summary != "Something went wrong: the frobnicator jammed." || unknown.LogLine() != unknown.Summary {
		t.Errorf("unknown error: %+v", unknown)
	}
	logged := Describe(&dav.StatusError{Method: "PROPFIND", Path: "/follow-me/AI-Chrome", Code: 405}, w).LogLine()
	if !strings.HasSuffix(logged, "(details: PROPFIND /follow-me/AI-Chrome: HTTP 405)") {
		t.Errorf("the log line lost the technical text: %q", logged)
	}
	if (Describe(nil, w) != Friendly{}) {
		t.Error("no error must describe nothing")
	}
}
