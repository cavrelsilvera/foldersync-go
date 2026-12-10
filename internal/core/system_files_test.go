package core

import (
	"os"
	"strings"
	"testing"

	"foldersync/internal/config"
)

// Turning on Skip temporary files for a pair that synced such
// files before deletes nothing on either side and keeps their records.
// Activity hears about the skipped set once, and again when it changes.
func TestSystemFilesAreSkippedAndKept(t *testing.T) {
	for _, tc := range []struct {
		name      string
		direction string
		mode      string
	}{
		{"upload mirror", config.DirUpload, config.ModeMirror},
		{"two-way", config.DirTwoWay, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.pair.Direction, e.pair.OneWayMode, e.pair.SyncTempFiles = tc.direction, tc.mode, true
			if err := e.pair.Normalize(); err != nil {
				t.Fatal(err)
			}
			e.write(e.locPath("doc.txt"), "doc")
			e.write(e.locPath("report.tmp"), "tmp")
			e.write(e.locPath("notes.temp"), "temp")
			e.sync()
			e.want(e.nasPath("report.tmp"), "tmp")

			e.pair.SyncTempFiles = false
			os.Remove(e.locPath("report.tmp")) // gone here, kept on the server
			e.write(e.nasPath("new.temp"), "server temp")
			got, err := e.syncErr(true)
			if err != nil {
				t.Fatal(err)
			}
			if got.DeletedLocal+got.DeletedRemote+got.Downloaded != 0 {
				t.Fatalf("summary %+v\nlogs: %v", got, e.logs)
			}
			e.want(e.nasPath("report.tmp"), "tmp")
			e.want(e.locPath("notes.temp"), "temp")
			if exists(e.locPath("new.temp")) {
				t.Fatal("a skipped server file was downloaded")
			}
			state, err := e.db.Load(e.pair.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, rel := range []string{"report.tmp", "notes.temp"} {
				if _, ok := state[rel]; !ok {
					t.Errorf("the record of %s was dropped", rel)
				}
			}
			if n := countSkipLines(e.logs); n != 1 {
				t.Fatalf("%d skip lines, want 1: %v", n, e.logs)
			}
			line := skipLine(e.logs)
			if !strings.Contains(line, "Skipped 3 temporary files (e.g. ") || strings.Count(line, ",") > 3 {
				t.Errorf("skip line = %q", line)
			}

			e.sync()
			if n := countSkipLines(e.logs); n != 0 {
				t.Fatalf("the same skipped set was logged again: %v", e.logs)
			}
			e.write(e.locPath("more.tmp"), "x")
			e.sync()
			if n := countSkipLines(e.logs); n != 1 {
				t.Fatalf("a changed skipped set was not logged: %v", e.logs)
			}
		})
	}
}

func skipLine(logs []string) string {
	for _, l := range logs {
		if strings.Contains(l, "temporary file") {
			return l
		}
	}
	return ""
}

func countSkipLines(logs []string) int {
	n := 0
	for _, l := range logs {
		if strings.Contains(l, "temporary file") {
			n++
		}
	}
	return n
}
