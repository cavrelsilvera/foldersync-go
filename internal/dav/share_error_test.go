package dav

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const collection = `<propstat><prop><resourcetype><collection/></resourcetype></prop><status>HTTP/1.1 200 OK</status></propstat>`

// shareServer lists the given shares at the root and answers 405 for every
// other PROPFIND, as DSM does for a shared folder that is not mounted.
// With rootWorks false the root answers 405 too.
func shareServer(t *testing.T, rootWorks bool, shares ...string) *httptest.Server {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" || !rootWorks {
			w.Header().Set("Allow", "POST,OPTIONS,HEAD,GET")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusMultiStatus)
		io.WriteString(w, `<multistatus xmlns="DAV:"><response><href>/</href>`+collection+`</response>`)
		for _, s := range shares {
			io.WriteString(w, `<response><href>/`+s+`</href>`+collection+`</response>`)
		}
		io.WriteString(w, `</multistatus>`)
	}))
	t.Cleanup(server.Close)
	return server
}

func shareClient(t *testing.T, server *httptest.Server) *Client {
	client, err := New(server.URL, "", "", Fingerprint(server.Certificate()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func TestShareErrorNamesMissingShare(t *testing.T) {
	client := shareClient(t, shareServer(t, true, "photo", "home%20movies"))
	_, err := client.Stat(context.Background(), "/follow-me/AI-Chrome")
	var share *ShareError
	var status *StatusError
	if !errors.As(err, &share) || share.Listed || share.Share != "follow-me" || !errors.As(err, &status) || status.Code != 405 {
		t.Fatalf("expected a missing-share error that unwraps to the 405, got %#v", err)
	}
	if !strings.Contains(err.Error(), `shared folder "follow-me" is not available over WebDAV`) ||
		!strings.Contains(err.Error(), "FolderSync keeps checking") {
		t.Fatalf("unexpected message: %v", err)
	}
}

func TestShareErrorListedShare(t *testing.T) {
	client := shareClient(t, shareServer(t, true, "photo", "follow-me"))
	_, err := client.List(context.Background(), "/follow-me/AI-Chrome")
	var share *ShareError
	if !errors.As(err, &share) || !share.Listed {
		t.Fatalf("expected a listed-share error, got %#v", err)
	}
	if !strings.Contains(err.Error(), "/follow-me/AI-Chrome is not served over WebDAV (HTTP 405)") {
		t.Fatalf("unexpected message: %v", err)
	}
}

func TestRoot405Unchanged(t *testing.T) {
	server := shareServer(t, false)
	_, err := shareClient(t, server).Stat(context.Background(), "/")
	var share *ShareError
	var status *StatusError
	if errors.As(err, &share) || !errors.As(err, &status) || status.Code != 405 {
		t.Fatalf("a 405 on the root must stay a plain StatusError, got %#v", err)
	}
	d := Diagnose(context.Background(), server.URL, "", "", TLSOptions{Pin: Fingerprint(server.Certificate())})
	if d.OK || !strings.Contains(d.Error, "not as a WebDAV server (HTTP 405)") {
		t.Fatalf("unexpected connection test result: %+v", d)
	}
}
