package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"foldersync/internal/config"
)

func TestCheckFolderName(t *testing.T) {
	existing := []string{"/share/Reports", "/share/photos"}
	good := map[string]string{"  Q4 plans ": "Q4 plans", "naïve": "naïve", ".hidden": ".hidden", strings.Repeat("a", 255): strings.Repeat("a", 255)}
	for in, want := range good {
		if got, err := CheckFolderName(in, existing); err != nil || got != want {
			t.Errorf("CheckFolderName(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := map[string]string{
		"": "enter a name", "   ": "enter a name", ".": "other than", "..": "other than",
		"a/b": "cannot contain", `a\b`: "cannot contain", "tab\there": "control", "bell\x07": "control",
		"\xff": "cannot be sent", ".fsync-trash": "reserved", ".FSYNC-x": "reserved",
		strings.Repeat("é", 128): "too long", "reports": "already here", "PHOTOS": "already here",
	}
	for in, want := range bad {
		if _, err := CheckFolderName(in, existing); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("CheckFolderName(%q) error = %v; want it to mention %q", in, err, want)
		}
	}
}

func TestCreateRemoteFolderWebDAV(t *testing.T) {
	e := newEnv(t)
	app, _ := newApp(t, e, nil)
	if err := os.MkdirAll(filepath.Join(e.nas, "data", "Taken"), 0o755); err != nil {
		t.Fatal(err)
	}
	created, err := app.CreateRemoteFolder(context.Background(), "/data", "New one", config.ProtocolWebDAV, "", nil)
	if err != nil || created != "/data/New one" {
		t.Fatalf("created %q, %v", created, err)
	}
	if fi, err := os.Stat(filepath.Join(e.nas, "data", "New one")); err != nil || !fi.IsDir() {
		t.Fatalf("folder missing on the server: %v", err)
	}
	if _, err := app.CreateRemoteFolder(context.Background(), "/data", "Taken", config.ProtocolWebDAV, "", nil); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("existing folder must be reported, got %v", err)
	}
	if _, err := app.CreateRemoteFolder(context.Background(), "/gone", "x", config.ProtocolWebDAV, "", nil); err == nil || !strings.Contains(err.Error(), "no longer exists") {
		t.Fatalf("missing parent must be reported, got %v", err)
	}
	if _, err := app.CreateRemoteFolder(context.Background(), "/data", ".fsync-x", config.ProtocolWebDAV, "", nil); err == nil {
		t.Fatal("reserved name reached the server")
	}
}

func TestCreateRemoteFolderSFTP(t *testing.T) {
	address, fingerprint, root, _ := startTestSFTP(t)
	e := newEnv(t)
	app, _ := newApp(t, e, nil)
	password := "pass"
	in := SFTPInput{SFTPServer: config.SFTPServer{Address: address, Username: "test", Fingerprint: fingerprint}, Password: &password}
	if err := app.SetSFTP(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "share"), 0o755); err != nil {
		t.Fatal(err)
	}
	created, err := app.CreateRemoteFolder(context.Background(), "/share", "Made by SFTP", config.ProtocolSFTP, "", nil)
	if err != nil || created != "/share/Made by SFTP" {
		t.Fatalf("created %q, %v", created, err)
	}
	if fi, err := os.Stat(filepath.Join(root, "share", "Made by SFTP")); err != nil || !fi.IsDir() {
		t.Fatalf("folder missing on the server: %v", err)
	}
	if _, err := app.CreateRemoteFolder(context.Background(), "/share", "Made by SFTP", config.ProtocolSFTP, "", nil); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("existing folder must be reported, got %v", err)
	}
	if _, err := app.CreateRemoteFolder(context.Background(), "/nowhere", "x", config.ProtocolSFTP, "", nil); err == nil || !strings.Contains(err.Error(), "no longer exists") {
		t.Fatalf("missing parent must be reported, got %v", err)
	}
}
