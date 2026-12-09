package desktop

import (
	"runtime"
	"strings"
	"time"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"

	"foldersync/internal/core"
	"testing"
)

func TestActivityPreviewShowsNewestEntriesFirst(t *testing.T) {
	var preview logPreview
	if _, err := preview.Write([]byte(strings.Repeat("2026-12-07 10:00:00 info  [A] older entry\n", 12000))); err != nil {
		t.Fatal(err)
	}
	if _, err := preview.Write([]byte("2026-12-07 10:00:01 info  [A] previous entry\r\n2026-12-07 10:00:02 error [B] newest entry\n  continued detail\n")); err != nil {
		t.Fatal(err)
	}
	got := preview.entries()
	if len(got) < 2 || got[0].message != "newest entry" || got[0].level != "Error" ||
		got[1].message != "previous entry" || !strings.Contains(got[0].raw, "\r\n  continued detail") || !preview.truncated {
		t.Fatal("the activity preview did not start with the newest retained entries")
	}
}

func TestActivityRefreshesForNewDeletions(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	app, err := core.Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	app.Log("Documents", "info", "previous event")
	d.window.Starting().Attach(func() { d.tabs.SetCurrentIndex(activityTab) })

	handle := d.window.Handle()
	deadline := time.Now().Add(8 * time.Second)
	logged := false
	const deletion = "detected local deletion: book.txt"
	callback := windows.NewCallback(func(_, _, _, _ uintptr) uintptr {
		if time.Now().After(deadline) && !d.activity.job.active {
			t.Error("the live activity preview never showed the new deletion")
			d.window.Close()
			return 0
		}
		rows := d.activity.model.rows
		if !logged && len(rows) > 0 && rows[0].message == "previous event" {
			app.Log("Documents", "info", deletion)
			logged = true
		} else if logged && len(rows) > 0 && rows[0].message == deletion {
			d.window.Close()
			return 0
		}
		d.activity.refresh(true)
		return 0
	})
	timer := win.SetTimer(handle, 1, 50, callback)
	if timer == 0 {
		t.Fatal("could not start the activity test timer")
	}
	defer win.KillTimer(handle, timer)
	d.window.Run()
}
