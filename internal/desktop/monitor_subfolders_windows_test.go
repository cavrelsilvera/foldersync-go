package desktop

import (
	"os"
	"path/filepath"
	"testing"

	"foldersync/internal/config"
)

// With Include subfolders off the folder monitor queues nothing for changes
// in subfolders, or for the subfolders themselves.
func TestMonitorIgnoresSubfoldersWhenOff(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "sub"), 0o755)
	os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(root, "sub", "b.txt"), []byte("x"), 0o644)
	w := &directoryWatch{path: root}
	f, _ := config.PairFilter(config.Pair{SkipSubfolders: true})
	w.filter.Store(f)
	for rel, want := range map[string]bool{"a.txt": false, "gone.txt": false, "sub": true, "sub/b.txt": true} {
		if got := w.filtered(rel); got != want {
			t.Errorf("filtered(%q) = %v, want %v", rel, got, want)
		}
	}
	w.filter.Store(nil)
	if w.filtered("sub/b.txt") || w.filtered("sub") {
		t.Error("with subfolders on, subfolder changes must count")
	}
}
