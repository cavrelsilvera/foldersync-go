package ftps

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"strings"
	"time"

	"foldersync/internal/dav"
)

// Diagnose tests an FTP connection one stage at a time: address, DNS, TCP,
// greeting, AUTH TLS, certificate, sign-in, data connection. It stops at the
// first stage that fails and never sends the password before the
// certificate passed.
func Diagnose(ctx context.Context, rawAddress, user, pass string, o dav.TLSOptions) dav.Diagnosis {
	var d dav.Diagnosis
	step := func(name string, ok bool, f string, a ...any) bool {
		d.Steps = append(d.Steps, dav.Step{Name: name, OK: ok, Detail: fmt.Sprintf(f, a...)})
		if !ok {
			d.Error = name + ": " + fmt.Sprintf(f, a...)
		}
		return ok
	}
	address, err := Address(rawAddress)
	if err != nil {
		step("Address", false, "%s", err.Error())
		return d
	}
	host, port, _ := net.SplitHostPort(address)
	step("Address", true, "%s, port %s", host, port)

	if net.ParseIP(host) == nil {
		ips, err := net.DefaultResolver.LookupHost(ctx, host)
		if err != nil {
			step("DNS lookup", false, "the name %s does not resolve to an address [%v]", host, err)
			return d
		}
		step("DNS lookup", true, "%s is %s", host, strings.Join(ips, ", "))
	}

	conn, err := (&net.Dialer{Timeout: dialTimeout}).DialContext(ctx, "tcp", address)
	if err != nil {
		step("TCP connection", false, "%s", strings.TrimPrefix(dav.Explain(err, address).Error(), "TCP: "))
		return d
	}
	defer conn.Close()
	step("TCP connection", true, "connected to %s", conn.RemoteAddr())

	conn.SetDeadline(time.Now().Add(dialTimeout))
	text := textproto.NewConn(conn)
	code, msg, err := text.ReadResponse(220)
	if err != nil {
		switch {
		case strings.HasPrefix(msg, "SSH-") || strings.Contains(err.Error(), "SSH-"):
			step("FTP greeting", false, "this port answers with SSH. Use an SFTP connection for it, or the FTP port (usually 21)")
		case port == "990":
			step("FTP greeting", false, "the server sent no FTP greeting. Port 990 normally uses implicit TLS, which FolderSync does not support; use the explicit TLS port (usually 21) [%v]", err)
		case code != 0:
			step("FTP greeting", false, "the server answered %d instead of 220: %s", code, msg)
		default:
			step("FTP greeting", false, "the server sent no FTP greeting. Check that this is the FTP port [%v]", err)
		}
		return d
	}
	step("FTP greeting", true, "%s", firstLine(msg))

	code, msg, err = command(text, "AUTH TLS")
	if err != nil || code != 234 {
		if err != nil {
			step("Explicit TLS", false, "the server did not answer AUTH TLS [%v]", err)
		} else {
			step("Explicit TLS", false, "the server refused AUTH TLS (%d %s). It may not offer encryption on this port, or encryption is turned off on the server", code, firstLine(msg))
		}
		return d
	}
	step("Explicit TLS", true, "the server accepted AUTH TLS")

	// The handshake accepts any certificate so it can be shown and judged
	// below. Only QUIT travels over this connection afterwards.
	tc := tls.Client(conn, &tls.Config{InsecureSkipVerify: true, ServerName: host, MinVersion: tls.VersionTLS12})
	if err := tc.HandshakeContext(ctx); err != nil {
		step("TLS handshake", false, "the server did not complete a TLS handshake [%v]", err)
		return d
	}
	cs := tc.ConnectionState()
	step("TLS handshake", true, "%s", tls.VersionName(cs.Version))
	if len(cs.PeerCertificates) == 0 {
		step("Certificate", false, "the server sent no certificate")
		return d
	}
	tc.Write([]byte("QUIT\r\n"))
	tc.Close()
	ci := dav.Inspect(cs.PeerCertificates[0], cs.PeerCertificates[1:], host, time.Now())
	d.Cert = ci
	if ok, approval := dav.JudgeCertificate(ci, o, step); !ok {
		d.NeedsApproval = approval
		return d
	}

	c, err := New(ctx, Options{Address: address, User: user, Password: pass, TLS: o})
	if err != nil {
		if Code(err) == 530 {
			step("FTP sign-in", false, "the server rejected the user name or password (530)")
		} else {
			step("FTP sign-in", false, "%s", err.Error())
		}
		return d
	}
	defer c.Close()
	step("FTP sign-in", true, "signed in as %s", user)

	if _, err := c.List(ctx, "/"); err != nil && Code(err) != 550 {
		step("Data connection", false, "%s", DataConnectionHint(err))
		return d
	}
	step("Data connection", true, "passive mode, encrypted")

	f := c.Features()
	var notes []string
	if f.SetTime {
		notes = append(notes, "keeps modified dates (MFMT)")
	} else {
		notes = append(notes, "cannot set modified dates (no MFMT): uploaded files show the upload time on the server")
	}
	if f.MLSD {
		notes = append(notes, "exact listings (MLSD)")
	} else if f.GetTime {
		notes = append(notes, "no MLSD; dates are read file by file, which is slower in large folders")
	} else {
		notes = append(notes, "no MLSD or MDTM; dates are only as exact as the folder listing")
	}
	step("Server features", true, "%s", strings.Join(notes, "; "))
	d.OK = true
	return d
}

// DataConnectionHint explains a failed data connection in plain words.
func DataConnectionHint(err error) string {
	switch Code(err) {
	case 425, 522:
		return fmt.Sprintf("the server refused the encrypted data connection. Many servers require the data connection to reuse the TLS session of the sign-in; that works with TLS 1.3, and with TLS 1.2 when the server issues session tickets. Ask the administrator to enable TLS 1.3 or session tickets, or to turn off the session reuse requirement [%v]", err)
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return fmt.Sprintf("no answer on the passive data port. A firewall between this computer and the server may block the server's passive port range [%v]", err)
	}
	return err.Error()
}

func command(text *textproto.Conn, line string) (int, string, error) {
	if err := text.PrintfLine("%s", line); err != nil {
		return 0, "", err
	}
	code, msg, err := text.ReadResponse(0)
	var proto *textproto.Error
	if errors.As(err, &proto) {
		return proto.Code, proto.Msg, nil
	}
	return code, msg, err
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimSpace(line)
}
