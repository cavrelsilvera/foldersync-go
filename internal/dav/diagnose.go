package dav

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

// Certificate problem codes.
const (
	ProblemExpired    = "expired"
	ProblemNotYet     = "not-yet-valid"
	ProblemHostname   = "hostname"
	ProblemSelfSigned = "self-signed"
	ProblemUntrusted  = "untrusted"
	ProblemChain      = "chain-expired" // a certificate above the server certificate is outside its dates
)

// ChainCert is one certificate of the chain the server served, leaf first.
type ChainCert struct {
	Role      string    `json:"role"` // "Server certificate" or "issuing certificate"
	Subject   string    `json:"subject"`
	Issuer    string    `json:"issuer"`
	NotBefore time.Time `json:"notBefore"`
	NotAfter  time.Time `json:"notAfter"`
	Expired   bool      `json:"expired"`
	NotYet    bool      `json:"notYet"`
}

type Problem struct {
	Code string `json:"code"`
	Text string `json:"text"`
}

// CertInfo describes the certificate the server presented.
type CertInfo struct {
	Fingerprint string      `json:"fingerprint"`
	Subject     string      `json:"subject"`
	Issuer      string      `json:"issuer"`
	Names       []string    `json:"names"`
	NotBefore   time.Time   `json:"notBefore"`
	NotAfter    time.Time   `json:"notAfter"`
	DaysLeft    int         `json:"daysLeft"`
	SelfSigned  bool        `json:"selfSigned"`
	Chain       []ChainCert `json:"chain"`
	Problems    []Problem   `json:"problems"`
}

// Has reports whether the certificate has a given problem.
func (c *CertInfo) Has(code string) bool {
	for _, p := range c.Problems {
		if p.Code == code {
			return true
		}
	}
	return false
}

// DateProblem reports whether the server certificate is outside its validity dates.
func (c *CertInfo) DateProblem() bool { return c.Has(ProblemExpired) || c.Has(ProblemNotYet) }

// Step is one stage of a connection test.
type Step struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// Diagnosis is the result of a connection test, stage by stage.
type Diagnosis struct {
	OK    bool      `json:"ok"`
	Steps []Step    `json:"steps"`
	Cert  *CertInfo `json:"cert,omitempty"`
	// NeedsApproval: the only obstacle is a certificate the user can approve.
	NeedsApproval bool   `json:"needsApproval"`
	Error         string `json:"error,omitempty"`
}

func day(t time.Time) string { return t.Local().Format("2 Jan 2006") }

// Inspect checks a certificate the same way for every operating system and
// names each problem separately.
func Inspect(leaf *x509.Certificate, intermediates []*x509.Certificate, host string, now time.Time) *CertInfo {
	ci := &CertInfo{Fingerprint: Fingerprint(leaf), Subject: leaf.Subject.String(), Issuer: leaf.Issuer.String(),
		NotBefore: leaf.NotBefore, NotAfter: leaf.NotAfter, Names: append([]string{}, leaf.DNSNames...),
		DaysLeft: int(leaf.NotAfter.Sub(now).Hours() / 24), Problems: []Problem{}}
	for _, ip := range leaf.IPAddresses {
		ci.Names = append(ci.Names, ip.String())
	}
	add := func(code, f string, a ...any) { ci.Problems = append(ci.Problems, Problem{code, fmt.Sprintf(f, a...)}) }

	checkAt := now
	switch {
	case now.After(leaf.NotAfter):
		days := int(now.Sub(leaf.NotAfter).Hours() / 24)
		add(ProblemExpired, "Expired: the certificate expired on %s (%d days ago). Renew it on the server.", day(leaf.NotAfter), days)
		checkAt = leaf.NotAfter.Add(-time.Minute)
	case now.Before(leaf.NotBefore):
		add(ProblemNotYet, "Not valid yet: the certificate starts on %s. Check the clock of this machine and of the server.", day(leaf.NotBefore))
		checkAt = leaf.NotBefore.Add(time.Minute)
	}
	if err := leaf.VerifyHostname(host); err != nil {
		names := strings.Join(ci.Names, ", ")
		if names == "" {
			names = "no host name at all"
		}
		add(ProblemHostname, "Host name mismatch: the certificate is issued for %s, not for %s.", names, host)
	}
	ci.Chain = []ChainCert{{Role: "Server certificate", Subject: leaf.Subject.String(), Issuer: leaf.Issuer.String(),
		NotBefore: leaf.NotBefore, NotAfter: leaf.NotAfter, Expired: now.After(leaf.NotAfter), NotYet: now.Before(leaf.NotBefore)}}
	var chainNotes []string
	for _, c := range intermediates {
		cc := ChainCert{Role: "issuing certificate", Subject: c.Subject.String(), Issuer: c.Issuer.String(),
			NotBefore: c.NotBefore, NotAfter: c.NotAfter, Expired: now.After(c.NotAfter), NotYet: now.Before(c.NotBefore)}
		ci.Chain = append(ci.Chain, cc)
		switch {
		case cc.Expired:
			chainNotes = append(chainNotes, fmt.Sprintf("Expired issuing certificate: the server also sends \"%s\", which expired on %s. The server certificate itself is a separate certificate with its own dates. Re-import or renew the certificate on the server together with its current intermediate certificates.", c.Subject.String(), day(c.NotAfter)))
		case cc.NotYet:
			chainNotes = append(chainNotes, fmt.Sprintf("Issuing certificate not valid yet: the server also sends \"%s\", which starts on %s.", c.Subject.String(), day(c.NotBefore)))
		}
	}
	ci.SelfSigned = bytes.Equal(leaf.RawSubject, leaf.RawIssuer) &&
		leaf.CheckSignature(leaf.SignatureAlgorithm, leaf.RawTBSCertificate, leaf.Signature) == nil
	// Chain check on its own: the dates and the name were judged above.
	pool := x509.NewCertPool()
	for _, c := range intermediates {
		pool.AddCert(c)
	}
	// An out-of-date certificate above the leaf only counts when the chain
	// check fails; machines often know a newer path to a trusted authority.
	_, err := leaf.Verify(x509.VerifyOptions{Intermediates: pool, CurrentTime: checkAt})
	var inv x509.CertificateInvalidError
	switch {
	case err == nil:
	case ci.SelfSigned:
		add(ProblemSelfSigned, "Self-signed: the server issued this certificate to itself, so no certificate authority vouches for it.")
	case len(chainNotes) > 0:
		for _, n := range chainNotes {
			add(ProblemChain, "%s", n)
		}
	case errors.As(err, &inv) && inv.Reason == x509.Expired:
		add(ProblemChain, "Expired certificate in the chain: a certificate above the server certificate is outside its validity dates on this machine [%v].", err)
	default:
		add(ProblemUntrusted, "Untrusted issuer: this machine does not trust \"%s\", which issued the certificate [%v].", leaf.Issuer.String(), err)
	}
	return ci
}

// Diagnose tests a connection one stage at a time: address, proxy, DNS, TCP,
// proxy tunnel, TLS, certificate, sign-in. It stops at the first stage that fails and never
// sends the password to a server whose certificate did not pass.
func Diagnose(ctx context.Context, rawURL, user, pass string, o TLSOptions) Diagnosis {
	var d Diagnosis
	step := func(name string, ok bool, f string, a ...any) bool {
		d.Steps = append(d.Steps, Step{name, ok, fmt.Sprintf(f, a...)})
		if !ok {
			d.Error = name + ": " + fmt.Sprintf(f, a...)
		}
		return ok
	}
	u, err := ParseURL(rawURL)
	if err != nil {
		step("Address", false, "%s", err.Error())
		return d
	}
	host, port := u.Hostname(), u.Port()
	if port == "" {
		port = "443"
	}
	step("Address", true, "%s, port %s", host, port)

	target := net.JoinHostPort(host, port)
	proxy, err := proxyFunc(o.Proxy)(&http.Request{URL: u})
	switch {
	case err != nil:
		step("Proxy", false, "the %s setting is not valid [%v]", proxyKind(o.Proxy), err)
		return d
	case proxy == nil:
		step("Proxy", true, "none; direct connection")
	case proxy.Scheme != "http":
		step("Proxy", true, "%s (%s); this test connects directly", proxy.Redacted(), proxyKind(o.Proxy))
		proxy = nil
	default:
		step("Proxy", true, "%s (%s)", proxy.Host, proxyKind(o.Proxy))
	}
	dialHost, addr := host, target
	if proxy != nil {
		dialHost, addr = proxy.Hostname(), proxy.Host
		if proxy.Port() == "" {
			addr = net.JoinHostPort(dialHost, "80")
		}
	}

	if net.ParseIP(dialHost) == nil {
		ips, err := net.DefaultResolver.LookupHost(ctx, dialHost)
		if err != nil {
			step("DNS lookup", false, "the name %s does not resolve to an address [%v]", dialHost, err)
			return d
		}
		step("DNS lookup", true, "%s is %s", dialHost, strings.Join(ips, ", "))
	}

	conn, err := (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		msg := strings.TrimPrefix(Explain(err, addr).Error(), "TCP: ")
		step("TCP connection", false, "%s", msg)
		return d
	}
	defer conn.Close()
	step("TCP connection", true, "connected to %s", conn.RemoteAddr())
	if proxy != nil {
		if err := connectTunnel(ctx, conn, target, proxy.Host, tunnelHeader(o.Proxy, proxy)); err != nil {
			step("Proxy tunnel", false, "%s", err.Error())
			return d
		}
		step("Proxy tunnel", true, "the proxy opened a connection to %s", target)
	}

	// The handshake accepts any certificate so it can be shown and judged
	// below. Nothing but the handshake travels over this connection.
	tc := tls.Client(conn, &tls.Config{InsecureSkipVerify: true, ServerName: host, MinVersion: tls.VersionTLS12})
	hctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := tc.HandshakeContext(hctx); err != nil {
		step("TLS handshake", false, "the server did not complete a TLS handshake. Check that this is the HTTPS port of the WebDAV server (5006), not the HTTP port (5005) [%v]", err)
		return d
	}
	cs := tc.ConnectionState()
	step("TLS handshake", true, "%s", tls.VersionName(cs.Version))
	if len(cs.PeerCertificates) == 0 {
		step("Certificate", false, "the server sent no certificate")
		return d
	}
	ci := Inspect(cs.PeerCertificates[0], cs.PeerCertificates[1:], host, time.Now())
	d.Cert = ci
	tc.Close()

	if ok, approval := JudgeCertificate(ci, o, step); !ok {
		d.NeedsApproval = approval
		return d
	}

	c, err := NewWith(rawURL, user, pass, o)
	if err != nil {
		step("WebDAV sign-in", false, "%s", err.Error())
		return d
	}
	defer c.Close()
	_, err = c.propfind(ctx, "/", "0")
	var se *StatusError
	switch {
	case err == nil || errors.Is(err, ErrNotFound):
		step("WebDAV sign-in", true, "signed in as %s", user)
		d.OK = true
	case errors.As(err, &se) && (se.Code == 405 || se.Code == 501 || se.Code == 400 || se.Code == 200):
		step("WebDAV sign-in", false, "the server answers, but not as a WebDAV server (HTTP %d). Check that the WebDAV Server package runs on this port", se.Code)
	default:
		step("WebDAV sign-in", false, "%s", err.Error())
	}
	return d
}

// JudgeCertificate reports through step whether the presented certificate may
// be used with the trust settings in o. approval is true when the only
// obstacle is a certificate the user can approve.
func JudgeCertificate(ci *CertInfo, o TLSOptions, step func(name string, ok bool, f string, a ...any) bool) (ok, approval bool) {
	texts := make([]string, len(ci.Problems))
	dateText := ""
	for i, p := range ci.Problems {
		texts[i] = p.Text
		if dateText == "" && (p.Code == ProblemExpired || p.Code == ProblemNotYet) {
			dateText = p.Text
		}
	}
	leafDate := ci.Has(ProblemExpired) || ci.Has(ProblemNotYet)
	pin := normPin(o.Pin)
	switch {
	case pin != "" && pin != ci.Fingerprint:
		step("Certificate", false, "the server presents a different certificate than the one you approved. Review the new one below")
		return false, true
	case pin != "" && leafDate && !o.AllowExpired:
		step("Certificate", false, "it is the certificate you approved, but: %s", dateText)
		return false, true
	case pin != "" && leafDate:
		step("Certificate", true, "it is the certificate you approved. You chose to use it outside its validity dates: %s", dateText)
	case pin != "":
		step("Certificate", true, "it is the certificate you approved; valid until %s", day(ci.NotAfter))
	case len(ci.Problems) > 0:
		step("Certificate", false, "%s", strings.Join(texts, " "))
		return false, true
	default:
		step("Certificate", true, "trusted; issued by %s; valid until %s", ci.Issuer, day(ci.NotAfter))
	}
	return true, false
}
