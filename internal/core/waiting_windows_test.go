package core

import (
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// A file another program still has open is not an error in automatic runs.
func TestAutomaticSyncWaitsForFileStillBeingWritten(t *testing.T) {
	e := newEnv(t)
	app, pair := automaticTestApp(t, e, e.local)
	e.write(e.locPath("copying.bin"), "first half")
	name, _ := windows.UTF16PtrFromString(e.locPath("copying.bin"))
	handle, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	app.StartWithAutomaticSync(time.Hour)
	waitFor(t, "automatic run with a locked file", 4*time.Second, func() bool {
		s := status(app, pair.ID)
		return !s.Running && !s.LastEnd.IsZero()
	})
	windows.CloseHandle(handle)
	s := status(app, pair.ID)
	if s.Summary.Errors != 0 || s.Summary.Waiting != 1 || s.LastError != "" {
		t.Fatalf("summary %+v, last error %q", s.Summary, s.LastError)
	}
	var waited bool
	for _, entry := range app.Logs(0) {
		waited = waited || (entry.Level == "info" && strings.Contains(entry.Msg, "waiting for copying.bin"))
		if entry.Level == "error" {
			t.Fatalf("logged an error: %s", entry.Msg)
		}
	}
	if !waited {
		t.Fatal("the run did not say it is waiting for the file")
	}
	app.SyncLocalChanges(pair.ID)
	waitFor(t, "upload after the file was closed", 4*time.Second, func() bool {
		return status(app, pair.ID).Summary.Uploaded == 1
	})
}
