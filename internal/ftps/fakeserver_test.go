package ftps

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"io"
	"math/big"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"foldersync/internal/dav"
)

// fakeServer is a small in-memory FTP server with explicit TLS, enough for
// the client's sign-in, SIZE/MDTM checks and passive STOR/RETR with REST.
type fakeServer struct {
	ln    net.Listener
	tls   *tls.Config
	pin   string
	mu    sync.Mutex
	files map[string][]byte
}

func newFakeServer(t *testing.T) *fakeServer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeServer{ln: ln, pin: dav.Fingerprint(cert), files: map[string][]byte{},
		tls: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()
	return s
}

func (s *fakeServer) options() Options {
	return Options{Address: s.ln.Addr().String(), User: "u", Password: "p", TLS: dav.TLSOptions{Pin: s.pin}}
}

func (s *fakeServer) put(p string, data []byte) {
	s.mu.Lock()
	s.files[p] = data
	s.mu.Unlock()
}

func (s *fakeServer) get(p string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.files[p]
	return data, ok
}

func (s *fakeServer) serve(conn net.Conn) {
	defer conn.Close()
	r, w := bufio.NewReader(conn), conn
	reply := func(format string, args ...any) { fmt.Fprintf(w, format+"\r\n", args...) }
	reply("220 ready")
	var data net.Listener
	var offset int64
	defer func() {
		if data != nil {
			data.Close()
		}
	}()
	accept := func() (net.Conn, bool) {
		if data == nil {
			reply("425 no data connection")
			return nil, false
		}
		c, err := data.Accept()
		data.Close()
		data = nil
		if err != nil {
			reply("425 no data connection")
			return nil, false
		}
		return tls.Server(c, s.tls), true
	}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd, arg, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
		switch strings.ToUpper(cmd) {
		case "AUTH":
			reply("234 TLS")
			tlsConn := tls.Server(conn, s.tls)
			r, w = bufio.NewReader(tlsConn), tlsConn
		case "USER":
			reply("331 password")
		case "PASS":
			reply("230 signed in")
		case "FEAT":
			reply("211-Features:\r\n MDTM\r\n SIZE\r\n REST STREAM\r\n211 End")
		case "TYPE", "OPTS", "PBSZ", "PROT", "NOOP":
			reply("200 ok")
		case "QUIT":
			reply("221 bye")
			return
		case "EPSV":
			if data, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
				reply("425 %v", err)
				continue
			}
			reply("229 Entering Extended Passive Mode (|||%d|)", data.Addr().(*net.TCPAddr).Port)
		case "REST":
			offset, _ = strconv.ParseInt(arg, 10, 64)
			reply("350 restarting")
		case "SIZE", "MDTM":
			file, ok := s.get(arg)
			switch {
			case !ok:
				reply("550 not found")
			case strings.EqualFold(cmd, "SIZE"):
				reply("213 %d", len(file))
			default:
				reply("213 20260101000000")
			}
		case "STOR":
			reply("150 send")
			dc, ok := accept()
			if !ok {
				continue
			}
			body, err := io.ReadAll(dc)
			dc.Close()
			if err != nil {
				reply("426 %v", err)
				continue
			}
			prior, _ := s.get(arg)
			s.put(arg, append(append([]byte(nil), prior[:min(int64(len(prior)), offset)]...), body...))
			offset = 0
			reply("226 stored")
		case "RETR":
			file, ok := s.get(arg)
			if !ok {
				reply("550 not found")
				continue
			}
			reply("150 sending")
			dc, ok := accept()
			if !ok {
				continue
			}
			_, err := dc.Write(file[min(int64(len(file)), offset):])
			offset = 0
			dc.Close()
			if err != nil {
				reply("426 %v", err)
				continue
			}
			reply("226 sent")
		default:
			reply("502 not implemented")
		}
	}
}
