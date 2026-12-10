package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestMissingLocalFolderIsOfferedNotCreated(t *testing.T) {
	a, saved := newApp(t, newEnv(t), nil)
	dir := filepath.Join(t.TempDir(), "airlocker", "out")
	p := saved
	p.ID, p.Name, p.Local = "", "Airlocker", dir
	_, err := a.SavePairWith(context.Background(), p, "")
	var missing *LocalMissingError
	if !errors.As(err, &missing) || missing.Path != dir {
		t.Fatalf("save of a missing folder = %v, want LocalMissingError for %s", err, dir)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("saving created the folder without asking")
	}
	if err := CreateLocalFolder(dir); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		t.Fatalf("folder not created: %v", err)
	}
	if _, err := a.SavePairWith(context.Background(), p, ""); err != nil {
		t.Fatalf("save after creating: %v", err)
	}
	if err := CreateLocalFolder("relative"); err == nil {
		t.Fatal("a relative folder was accepted")
	}
}
