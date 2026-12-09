package desktop

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/lxn/walk"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

func TestTrayStatusSumsUpThePairs(t *testing.T) {
	retry := time.Date(2026, 12, 9, 18, 41, 0, 0, time.Local)
	pair := func(name string, st core.PairStatus) core.PairView {
		return core.PairView{Pair: config.Pair{Name: name}, Status: st}
	}
	disabled := pair("off", core.PairStatus{LastError: "boom"})
	disabled.Disabled = true
	cases := []struct {
		name   string
		pairs  []core.PairView
		paused bool
		act    trayActivity
		kind   trayKind
		tip    string
	}{
		{"synced", []core.PairView{pair("a", core.PairStatus{})}, false, trayActivity{}, traySynced, "FolderSync — all synced"},
		{"syncing", []core.PairView{pair("a", core.PairStatus{Running: true})}, false, trayActivity{3, 42, 100}, traySyncing, "Syncing 3 files · 42%"},
		{"one file", []core.PairView{pair("a", core.PairStatus{Running: true})}, false, trayActivity{1, 0, 0}, traySyncing, "Syncing 1 file"},
		{"unavailable", []core.PairView{pair("upload", core.PairStatus{RetryAt: retry})}, false, trayActivity{}, trayAttention, "upload: server unavailable, retrying at 6:41 PM"},
		{"error", []core.PairView{pair("a", core.PairStatus{LastError: "x"})}, false, trayActivity{}, trayError, "a: needs attention"},
		{"paused", []core.PairView{pair("a", core.PairStatus{Running: true})}, true, trayActivity{}, trayIdle, "FolderSync — paused"},
		{"none active", []core.PairView{disabled}, false, trayActivity{}, trayIdle, "FolderSync — no active folder pairs"},
		{"attention beats error", []core.PairView{pair("a", core.PairStatus{LastError: "x"}), pair("b", core.PairStatus{NeedsConfirm: true})}, false, trayActivity{}, trayAttention, "b: deletions are waiting for your approval"},
	}
	for _, c := range cases {
		got := trayStatusFor(c.pairs, c.paused, c.act)
		if got.kind != c.kind || got.tip != c.tip {
			t.Errorf("%s: got %v %q, want %v %q", c.name, got.kind, got.tip, c.kind, c.tip)
		}
	}
	if long := trimTip(strings.Repeat("x", 200)); len([]rune(long)) != 127 {
		t.Errorf("tooltip not cut to 127 characters: %d", len([]rune(long)))
	}
}

// The ring turns only while syncing; any other state leaves no timer.
func TestTrayTickerRunsOnlyWhileSyncing(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	window, err := walk.NewMainWindow()
	if err != nil {
		t.Fatal(err)
	}
	defer window.Dispose()
	tray := &desktopTray{window: window}
	for _, kind := range []trayKind{traySynced, trayIdle, trayAttention, trayError} {
		tray.setStatus(trayStatus{kind: kind, tip: "idle"})
		if tray.turning() {
			t.Fatalf("ticker runs in state %v", kind)
		}
	}
	tray.setStatus(trayStatus{traySyncing, "Syncing 1 file"})
	if !tray.turning() {
		t.Fatal("ticker did not start while syncing")
	}
	tray.setStatus(trayStatus{traySyncing, "Syncing 2 files"})
	ticker := tray.ticker
	tray.setStatus(trayStatus{traySyncing, "Syncing 3 files"})
	if tray.ticker != ticker {
		t.Fatal("a new tooltip started a second ticker")
	}
	tray.setStatus(trayStatus{traySynced, "FolderSync — all synced"})
	if tray.turning() || tray.frame != 0 {
		t.Fatal("ticker kept running after the sync ended")
	}
}

func TestTrayIconsRenderForEveryLook(t *testing.T) {
	for _, light := range []bool{true, false} {
		for _, dpi := range []int{96, 120, 144, 192} {
			icons, err := renderIcons(trayLook{dpi: dpi, light: light})
			if err != nil {
				t.Fatal(err)
			}
			if len(icons) != 4+trayFrames {
				t.Fatalf("%d icons at %d dpi", len(icons), dpi)
			}
			disposeIcons(icons)
		}
	}
}
