// testnas is a throwaway WebDAV server with a self-signed certificate.
// It stands in for the NAS during development:
//
//	testnas <folder> <port> [expired|notyet|wronghost]
//
// The optional third argument breaks the certificate on purpose.
// User name "user", password "pass".
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"time"

	"golang.org/x/net/webdav"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Println("usage: testnas <folder> <port> [expired|notyet|wronghost]")
		os.Exit(2)
	}
	fault := ""
	if len(os.Args) > 3 {
		fault = os.Args[3]
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "synology"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(1, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	switch fault {
	case "expired":
		tpl.NotBefore, tpl.NotAfter = time.Now().AddDate(-1, 0, 0), time.Now().AddDate(0, 0, -20)
	case "notyet":
		tpl.NotBefore, tpl.NotAfter = time.Now().AddDate(0, 0, 20), time.Now().AddDate(1, 0, 0)
	case "wronghost":
		tpl.IPAddresses, tpl.DNSNames = nil, []string{"other-nas.example.com"}
	}
	der, _ := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	dav := &webdav.Handler{FileSystem: webdav.Dir(os.Args[1]), LockSystem: webdav.NewMemLS()}
	srv := &http.Server{Addr: "127.0.0.1:" + os.Args[2],
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if u, p, ok := r.BasicAuth(); !ok || u != "user" || p != "pass" {
				w.Header().Set("WWW-Authenticate", `Basic realm="testnas"`)
				w.WriteHeader(401)
				return
			}
			dav.ServeHTTP(w, r)
		})}
	fmt.Println("test NAS on https://127.0.0.1:" + os.Args[2])
	fmt.Println(srv.ListenAndServeTLS("", ""))
}
