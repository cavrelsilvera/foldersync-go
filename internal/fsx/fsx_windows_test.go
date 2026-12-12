package fsx

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// A share without file indexes must not make every folder look the same.
func TestFileIDUnknownWithoutIndex(t *testing.T) {
	if id := fileID(windows.ByHandleFileInformation{VolumeSerialNumber: 7}); id != "" {
		t.Fatalf("id without file index = %q, want unknown", id)
	}
	if id := fileID(windows.ByHandleFileInformation{VolumeSerialNumber: 7, FileIndexLow: 9}); id != "7:0:9" {
		t.Fatalf("id = %q", id)
	}
}

// The upload's own handle never stops another program from renaming the file.
func TestOpenSourceLetsOthersRenameTheFile(t *testing.T) {
	dir := t.TempDir()
	from, to := filepath.Join(dir, "set.7z.001"), filepath.Join(dir, "set.7z")
	if err := os.WriteFile(from, []byte("volume"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := OpenSource(from)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := os.Rename(from, to); err != nil {
		t.Fatalf("rename while the upload reads the file: %v", err)
	}
	b := make([]byte, 6)
	if _, err := f.ReadAt(b, 0); err != nil || string(b) != "volume" {
		t.Fatalf("read after the rename: %q, %v", b, err)
	}
	if _, err := f.Stat(); err != nil {
		t.Fatal(err)
	}
}
