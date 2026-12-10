package core

import (
	"path/filepath"
	"testing"
	"time"

	"foldersync/internal/config"
)

// Only run folders with FolderSync's own stamp older than the limit go,
// on both sides; other names and newer runs stay.
func TestEmptyTrashRemovesOnlyOldRunFolders(t *testing.T) {
	for _, days := range []int{0, 7} {
		e := newEnv(t)
		e.pair.Direction, e.pair.OneWayMode, e.pair.TrashDays = config.DirUpload, config.ModeCopy, days
		old := time.Now().AddDate(0, 0, -8).Format(stampLayout)
		recent := time.Now().AddDate(0, 0, -6).Format(stampLayout)
		keep := []string{recent, "notes", "2020-01-01", "20200101-000000x"}
		for _, side := range []func(string) string{e.locPath, e.nasPath} {
			for _, name := range append([]string{old}, keep...) {
				e.write(side(filepath.ToSlash(filepath.Join(trashDir, name, "sub", "f.bin"))), "12345")
			}
		}
		e.sync()
		for _, side := range []func(string) string{e.locPath, e.nasPath} {
			if gone := !exists(side(trashDir + "/" + old)); gone != (days > 0) {
				t.Errorf("days %d: old run folder removed %v", days, gone)
			}
			for _, name := range keep {
				if !exists(side(trashDir + "/" + name + "/sub/f.bin")) {
					t.Errorf("days %d: %s was removed", days, name)
				}
			}
		}
		if days > 0 && (!hasLog(e.logs, "emptied trash folder "+old+" on this computer (5 B") || !hasLog(e.logs, "emptied trash folder "+old+" on the server (5 B")) {
			t.Errorf("no emptied lines: %v", e.logs)
		}
	}
}
