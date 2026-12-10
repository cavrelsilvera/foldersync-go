package desktop

import (
	"strings"
	"testing"
	"time"

	"github.com/lxn/walk"

	"foldersync/internal/core"
)

func TestTransferRowsShowFileDirectionAndEstimatesFromNewBytes(t *testing.T) {
	now := time.Now()
	upload := core.TransferView{ID: 1, PairID: "archive", Pair: "Archive", File: "reports/first.zip",
		LocalRoot: `C:\Archive`, RemoteRoot: "/save", Upload: true, Started: now.Add(-time.Minute), Size: 900, Bytes: 600, ResumeBytes: 500}
	download := upload
	download.ID, download.Upload = 2, false
	failed := upload
	failed.ID, failed.Finished, failed.Error = 3, now, "permission denied"
	done := upload
	done.ID, done.Finished, done.Bytes = 4, now, 900
	old := upload
	old.Bytes = 0
	views := []core.TransferView{upload, download, failed, done}
	rates := transferRates([]core.TransferView{old}, views, time.Second)
	rows, uploads, downloads := liveTransferRows(views, rates, now)

	if uploads != 1 || downloads != 1 || len(rows) != 2 {
		t.Fatalf("want one row per file in flight: %+v", rows)
	}
	up := rows[0]
	if got := up.cells; got[transferFileColumn] != "first.zip" || got[transferDirectionColumn] != "Upload" ||
		got[transferSizeColumn] != "600 B of 900 B" || got[transferSpeedColumn] != "100 B/s" || got[transferTimeColumn] != "0:00:03" {
		t.Fatalf("wrong upload cells: %+v", got)
	}
	if up.parent != `C:\Archive\reports` || up.pair != "Archive" || !up.inFlight || up.progress != 666 {
		t.Fatalf("wrong upload row: %+v", up)
	}
	if up.details[detailFrom] != `C:\Archive\reports\first.zip` || up.details[detailTo] != "/save/reports/first.zip" ||
		!strings.Contains(up.details[detailResumed], "byte 500") || up.local != `C:\Archive\reports\first.zip` {
		t.Fatalf("details did not keep the full paths and resume offset: %+v", up.details)
	}
	if down := rows[1]; down.parent != "/save/reports" || down.cells[transferDirectionColumn] != "Download" ||
		down.cells[transferTimeColumn] != "—" || down.details[detailFrom] != "/save/reports/first.zip" {
		t.Fatalf("wrong download row: %+v", down)
	}
	recent := recentTransferRows(views, now)
	if len(recent) != 2 {
		t.Fatalf("want the failed and the finished file in recent results: %+v", recent)
	}
	if f := recent[0]; f.cells[transferStatusColumn] != "Upload failed" || f.details[detailError] != failed.Error ||
		f.tone != toneFailed || f.inFlight {
		t.Fatalf("the failed transfer was not shown as failed: %+v", f)
	}
	if d := recent[1]; d.cells[transferStatusColumn] != "✓ Uploaded" || d.cells[transferSizeColumn] != "900 B" || d.tone != toneDone {
		t.Fatalf("the finished transfer has no check mark or final size: %+v", d)
	}
}

func TestTransferEmptyStateExplainsWhatAppearsHere(t *testing.T) {
	for _, c := range []struct {
		recent, paused bool
		title          string
	}{
		{false, false, "Nothing is transferring right now"},
		{false, true, "Syncing is paused"},
		{true, true, "No recent results"},
	} {
		if title, hint := transferEmptyText(c.recent, c.paused); title != c.title || hint == "" {
			t.Errorf("transferEmptyText(%v, %v) = %q, %q; want title %q", c.recent, c.paused, title, hint, c.title)
		}
	}
}

func TestFlatBarGeometryIsPixelExact(t *testing.T) {
	for _, c := range []struct{ width, value, want int }{
		{200, 0, 0}, {200, 1000, 200}, {200, 1200, 200}, {200, -5, 0}, {301, 500, 150}, {0, 700, 0},
	} {
		if got := fillWidth(c.width, c.value); got != c.want {
			t.Errorf("fillWidth(%d, %d) = %d, want %d", c.width, c.value, got, c.want)
		}
	}
	bar := centerBar(walk.Rectangle{X: 4, Y: 10, Width: 90, Height: 30}, 6)
	if bar != (walk.Rectangle{X: 4, Y: 22, Width: 90, Height: 6}) {
		t.Fatalf("centered bar = %+v", bar)
	}
	if bar := centerBar(walk.Rectangle{Height: 4, Width: 10}, 9); bar.Height != 4 || bar.Y != 0 {
		t.Fatalf("bar taller than its cell: %+v", bar)
	}
}

func TestButtonTextMarginScalesWithDPI(t *testing.T) {
	if m := buttonTextMargin(96); m.Left != 12 || m.Right != 12 || m.Top != 3 || m.Bottom != 3 {
		t.Fatalf("96 DPI margin = %+v", m)
	}
	if m := buttonTextMargin(144); m.Left != 18 || m.Top != 4 {
		t.Fatalf("144 DPI margin = %+v", m)
	}
}

func TestTransferOverviewSummarizesSpeedAndTimeLeft(t *testing.T) {
	views := []core.TransferView{
		{ID: 1, Upload: true, Size: 2048, Bytes: 1024},
		{ID: 2, Upload: true, Size: 1024, Bytes: 512},
		{ID: 3, Upload: true, Size: 10, Bytes: 10, Finished: time.Now()},
	}
	if got, want := overviewStats(views, map[uint64]int64{1: 512, 2: 256}), "1.5 KiB of 3.0 KiB at 768 B/s, 0:00:02 left"; got != want {
		t.Fatalf("overview = %q, want %q", got, want)
	}
	if got := overviewStats(views[:1], nil); got != "1.0 KiB of 2.0 KiB" {
		t.Fatalf("unmeasured overview = %q", got)
	}
	for _, c := range []struct {
		uploads, downloads int
		want               string
	}{
		{3, 1, "Uploading 3 files and downloading 1"},
		{1, 0, "Uploading 1 file"},
		{0, 2, "Downloading 2 files"},
	} {
		if got := transferHeading(c.uploads, c.downloads); got != c.want {
			t.Errorf("transferHeading(%d, %d) = %q, want %q", c.uploads, c.downloads, got, c.want)
		}
	}
	if transferToneOf(views[2]) != toneDone || transferToneOf(core.TransferView{Error: "x"}) != toneFailed {
		t.Fatal("wrong transfer tone")
	}
}

func TestFinishedTransferRowsShowAverageSpeed(t *testing.T) {
	now := time.Now()
	done := core.TransferView{ID: 1, File: "big.7z", Upload: true, Started: now.Add(-4 * time.Second), Finished: now,
		Size: 20 << 20, Bytes: 20 << 20}
	resumed := done
	resumed.ID, resumed.ResumeBytes = 2, 12<<20
	failed := done
	failed.ID, failed.Error = 3, "connection lost"
	stopped := failed
	stopped.ID, stopped.Stopped = 4, true
	empty := done
	empty.ID, empty.Size, empty.Bytes = 5, 0, 0
	quick := done
	quick.ID, quick.Started = 6, now.Add(-10*time.Millisecond)
	rows := recentTransferRows([]core.TransferView{done, resumed, failed, stopped, empty, quick}, now)
	want := []string{"5.0 MiB/s", "2.0 MiB/s", "—", "—", "—", "—"}
	for i, row := range rows {
		if got := row.cells[transferSpeedColumn]; got != want[i] {
			t.Errorf("row %d speed = %q, want %q", i+1, got, want[i])
		}
	}
	if got := rows[0].cells; got[transferSizeColumn] != "20.0 MiB" || got[transferStatusColumn] != "✓ Uploaded" {
		t.Errorf("finished row cells: %q", got)
	}
}
