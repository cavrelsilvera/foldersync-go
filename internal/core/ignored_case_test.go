package core

import "testing"

// The always-skipped names are junk in any letter case on every system.
func TestAlwaysSkippedNamesIgnoreCase(t *testing.T) {
	for _, name := range []string{"THUMBS.DB", "@EADIR", "Desktop.INI", ".DS_STORE", "#RECYCLE", "~WRL0001.TMP", "movie.CRDOWNLOAD"} {
		if !IsIgnoredSyncName(name) {
			t.Errorf("IsIgnoredSyncName(%q) = false", name)
		}
	}
	for _, name := range []string{"thumbs.dbx", "eadir", "report.txt"} {
		if IsIgnoredSyncName(name) {
			t.Errorf("IsIgnoredSyncName(%q) = true", name)
		}
	}
}
