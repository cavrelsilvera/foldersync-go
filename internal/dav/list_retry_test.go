package dav

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestListRetriesTruncatedResponses(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := calls.Add(1)
		if call == 1 {
			socket, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			socket.Close()
			return
		}
		w.WriteHeader(http.StatusMultiStatus)
		if call == 2 {
			io.WriteString(w, "<multistatus xmlns=\"DAV:\"><response><href>/share/incomplete</href>")
			return
		}
		io.WriteString(w, "<multistatus xmlns=\"DAV:\"><response><href>/share/complete</href>"+
			"<propstat><prop><resourcetype/></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>")
	}))
	defer server.Close()
	client, err := New(server.URL, "", "", Fingerprint(server.Certificate()))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	listing, err := client.List(context.Background(), "/share")
	if err != nil || len(listing) != 1 || listing[0].Name != "complete" || calls.Load() != 3 {
		t.Fatalf("expected only the complete listing after retries: %+v, err=%v, requests=%d", listing, err, calls.Load())
	}
}
