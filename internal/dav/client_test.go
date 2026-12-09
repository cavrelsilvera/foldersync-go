package dav

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestStatMergesSuccessfulDateProperties(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMultiStatus)
		io.WriteString(w, "<multistatus xmlns=\"DAV:\" xmlns:f=\"urn:foldersync\">"+
			"<response><href>/file.txt</href>"+
			"<propstat><prop><resourcetype/><getcontentlength>10</getcontentlength>"+
			"<getlastmodified>Sat, 03 Feb 2024 04:05:06 GMT</getlastmodified><getetag>\"version\"</getetag></prop>"+
			"<status>HTTP/1.1 200 OK</status></propstat>"+
			"<propstat><prop><f:mtime>saved date record</f:mtime></prop>"+
			"<status>HTTP/1.1 200 OK</status></propstat>"+
			"</response></multistatus>")
	}))
	defer server.Close()
	client, err := New(server.URL, "", "", Fingerprint(server.Certificate()))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	entry, err := client.Stat(context.Background(), "/file.txt")
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2024, 2, 3, 4, 5, 6, 0, time.UTC)
	if !entry.ModTime.Equal(want) || entry.Size != 10 || entry.Version() != "\"version\"" || entry.Stamp != "saved date record" {
		t.Fatalf("lost properties from the separate successful responses: %+v", entry)
	}
}
