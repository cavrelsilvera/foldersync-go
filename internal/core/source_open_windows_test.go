package core

import (
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// 7-Zip and other archivers keep a volume open for writing while letting
// others read it, then write its header last. The upload waits for that.
func TestAutomaticSyncWaitsForAFileOpenForWritingThatAllowsReading(t *testing.T) {
	e := newEnv(t)
	app, pair := automaticTestApp(t, e, e.local)
	e.write(e.locPath("archive.7z.001"), "volume without its header")
	name, _ := windows.UTF16PtrFromString(e.locPath("archive.7z.001"))
	handle, err := windows.CreateFile(name, windows.GENERIC_WRITE, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	app.StartWithAutomaticSync(time.Hour)
	waitFor(t, "automatic run with a volume still open for writing", 4*time.Second, func() bool {
		s := status(app, pair.ID)
		return !s.Running && !s.LastEnd.IsZero()
	})
	windows.CloseHandle(handle)
	s := status(app, pair.ID)
	if s.Summary.Errors != 0 || s.Summary.Waiting != 1 || s.Summary.Uploaded != 0 || exists(e.nasPath("archive.7z.001")) {
		t.Fatalf("summary %+v, last error %q", s.Summary, s.LastError)
	}
	app.SyncLocalChanges(pair.ID)
	waitFor(t, "upload after the volume was closed", 4*time.Second, func() bool {
		return status(app, pair.ID).Summary.Uploaded == 1
	})
}
