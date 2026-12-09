package core

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/dav"
)

func TestNamedProfilesRouteEachPairToItsOwnServer(t *testing.T) {
	davA, davB := newEnv(t), newEnv(t)
	addressA, fingerprintA, rootA, _ := startTestSFTP(t)
	addressB, fingerprintB, rootB, _ := startTestSFTP(t)
	app, err := Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	app.Start()
	ctx := context.Background()
	pass := "pass"

	type fixture struct {
		name, protocol, id, nas string
	}
	fixtures := []fixture{
		{name: "First WebDAV", protocol: config.ProtocolWebDAV, nas: davA.nasPath("sample.txt")},
		{name: "Second WebDAV", protocol: config.ProtocolWebDAV, nas: davB.nasPath("sample.txt")},
		{name: "First SFTP", protocol: config.ProtocolSFTP, nas: filepath.Join(rootA, "data", "sync", "sample.txt")},
		{name: "Second SFTP", protocol: config.ProtocolSFTP, nas: filepath.Join(rootB, "data", "sync", "sample.txt")},
	}
	for i, server := range []*env{davA, davB} {
		id, err := app.SaveWebDAV(ServerInput{ConnectionID: NewConnectionID, Name: fixtures[i].name,
			URL: server.srv.URL, Username: "user", Password: &pass, Pinned: dav.Fingerprint(server.srv.Certificate())})
		if err != nil {
			t.Fatal(err)
		}
		fixtures[i].id = id
	}
	for i, server := range []config.SFTPServer{
		{Address: addressA, Username: "test", Fingerprint: fingerprintA},
		{Address: addressB, Username: "test", Fingerprint: fingerprintB},
	} {
		id, err := app.SaveSFTPConnection(ctx, SFTPInput{ConnectionID: NewConnectionID, Name: fixtures[i+2].name, SFTPServer: server, Password: &pass})
		if err != nil {
			t.Fatal(err)
		}
		fixtures[i+2].id = id
	}

	pairs := make([]config.Pair, 0, len(fixtures))
	for _, server := range fixtures {
		local := t.TempDir()
		davA.write(filepath.Join(local, "sample.txt"), server.name)
		pair, err := app.SavePair(config.Pair{Name: server.name, Local: local, Remote: "/data/sync",
			Transport: server.protocol, ConnectionID: server.id})
		if err != nil {
			t.Fatal(err)
		}
		pairs = append(pairs, pair)
		if st := runOnce(t, app, pair.ID); st.LastError != "" || st.Summary.Uploaded != 1 {
			t.Fatalf("incorrect sync result for %s: %+v", server.name, st)
		}
		davA.want(server.nas, server.name)
	}
	for _, server := range fixtures {
		davA.want(server.nas, server.name)
		listing, err := app.BrowseRemoteConnection(ctx, "/data", server.protocol, server.id)
		if err != nil || len(listing.Dirs) != 1 || listing.Dirs[0] != "/data/sync" {
			t.Fatalf("incorrect browse for %s: %+v %v", server.name, listing, err)
		}
	}
	stored, err := config.Open(app.Dir)
	if err != nil || len(stored.Get().Connections) != 4 {
		t.Fatalf("connection profiles were not saved: %v", err)
	}
	edit := pairs[0]
	edit.ConnectionID = fixtures[1].id
	if _, err := app.SavePair(edit); !errors.Is(err, ErrPathChanged) {
		t.Fatalf("switching saved connections should require a re-scan: %v", err)
	}
	preview, err := app.PreviewChange(ctx, edit)
	if err != nil || !preview.ConnectionChanged || preview.CanMove {
		t.Fatalf("re-scan preview for a switched connection: %+v %v", preview, err)
	}
	if _, err := app.SavePairWith(ctx, edit, ChangeRescan); err != nil {
		t.Fatal(err)
	}
	if state, err := app.db.Load(edit.ID); err != nil || len(state) != 0 {
		t.Fatalf("history from the old connection remains: %+v %v", state, err)
	}
}
