package core

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// A local folder that is gone (share offline, drive unplugged) stops the scan
// before the sync plans anything, so it never reads as "every file deleted".
func TestMissingLocalRootStopsTheScan(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{filepath.Join(dir, "gone"), filepath.Join(dir, "gone", "deeper"), file} {
		sc, err := scanLocal(context.Background(), root, false, nil)
		if err == nil || sc != nil {
			t.Fatalf("scan of %s = %v, %v; want an error and no listing", root, sc, err)
		}
	}
	if _, err := scanLocal(context.Background(), filepath.Join(dir, "gone"), false, nil); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing root error = %v, want not exist", err)
	}
}