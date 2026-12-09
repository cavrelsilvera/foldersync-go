package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

func TestLocalChangesBadgeNeverQueuesSync(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	app, err := core.Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	app.Start()
	defer app.Close()

	folder := t.TempDir()
	nested := filepath.Join(folder, "inside")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	pair, err := app.SavePair(config.Pair{Name: "Local folder", Local: folder, Remote: "/test"})
	if err != nil {
		t.Fatal(err)
	}

	other, err := app.SavePair(config.Pair{Name: "Other folder", Local: t.TempDir(), Remote: "/other"})
	if err != nil {
		t.Fatal(err)
	}

	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	defer d.monitor.stop()

	if len(d.monitor.watches) != 0 {
		t.Fatal("folder monitoring must be off when the app opens")
	}
	pair.MonitorLocal = true
	if _, err := app.SavePair(pair); err != nil {
		t.Fatal(err)
	}
	d.refresh()
	watch := d.monitor.watches[pair.ID]
	if watch == nil || d.monitor.watches[other.ID] != nil {
		t.Fatal("the monitor must watch only the pair that opted in")
	}
	waitForMonitor(t, func() bool { return watch.armed.Load() || watch.failure.Load() != nil })
	if failure := watch.failure.Load(); failure != nil {
		t.Fatal(*failure)
	}

	if err := os.WriteFile(filepath.Join(nested, "note.txt"), []byte("local edit"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitForMonitor(t, watch.changed.Load)
	d.refresh()
	if d.model.Value(0, 5) != localChangesDetected || !strings.Contains(d.cards.cards[0].shown.detail, strings.ToLower(localChangesDetected)) {
		t.Fatal("the native window did not show the detected change")
	}
	for _, view := range app.PairViews() {
		if st := view.Status; st.Queued || st.Running || !st.LastStart.IsZero() {
			t.Fatalf("a folder notification started or queued sync: %+v", st)
		}
	}

	if err := os.Remove(filepath.Join(nested, "note.txt")); err != nil {
		t.Fatal(err)
	}
	waitForMonitor(t, func() bool { return len(watch.removed) > 0 })
	d.refresh()
	logged := false
	for _, entry := range app.Logs(0) {
		if entry.Pair == pair.Name && entry.Msg == "detected local deletion: inside/note.txt" {
			logged = true
		}
	}
	if !logged {
		t.Fatal("the watched deletion did not appear in Activity")
	}

	d.clearChangeNotice()
	if watch.changed.Load() || d.cards.cards[0].clearNotice.Enabled() {
		t.Fatal("the change notice did not clear")
	}
	pair.MonitorLocal = false
	if _, err := app.SavePair(pair); err != nil {
		t.Fatal(err)
	}
	d.refresh()
	select {
	case <-watch.done:
	case <-time.After(5 * time.Second):
		t.Fatal("disabling the monitor did not stop the directory watch")
	}
	if d.model.Value(0, 5) != "Off" {
		t.Fatal("window still displays a live monitor after disabling it")
	}
}

func waitForMonitor(t *testing.T, ready func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if ready() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("timed out waiting for a Windows folder notification")
}

func TestTrayMinimizesAndRestoresWindow(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	icon, err := walk.NewIconFromResourceId(2)
	if err != nil {
		t.Fatalf("load the embedded FolderSync icon: %v", err)
	}
	defer icon.Dispose()
	window, err := walk.NewMainWindow()
	if err != nil {
		t.Fatal(err)
	}
	defer window.Dispose()
	if err := window.SetLayout(walk.NewVBoxLayout()); err != nil {
		t.Fatal(err)
	}
	if err := window.SetIcon(icon); err != nil {
		t.Fatal(err)
	}
	if win.FindWindow(syscall.StringToUTF16Ptr("Shell_TrayWnd"), nil) == 0 {
		t.Skip("this desktop has no Windows notification area")
	}
	reads, light := 0, true
	readTheme := taskbarIsLight
	taskbarIsLight = func() bool { reads++; return light }
	defer func() { taskbarIsLight = readTheme }()
	tray, err := installTray(window, icon)
	if err != nil {
		message, _, _ := strings.Cut(err.Error(), "\n")
		t.Fatalf("could not install the icon in the Windows notification area: %s", message)
	}
	if tray.icons == nil || tray.look.dpi == 0 {
		t.Fatal("the tray did not load the sync ring icon")
	}
	broadcast := func(area string) {
		p, _ := syscall.UTF16PtrFromString(area)
		win.SendMessage(window.Handle(), win.WM_SETTINGCHANGE, 0, uintptr(unsafe.Pointer(p)))
	}
	broadcast("Policy")
	if reads != 1 || !tray.look.light {
		t.Fatalf("theme read %d times, light %v; want once at start", reads, tray.look.light)
	}
	light = false
	broadcast("ImmersiveColorSet")
	if reads != 2 || tray.look.light {
		t.Fatalf("after a theme change: read %d times, light %v", reads, tray.look.light)
	}

	window.Show()
	win.ShowWindow(window.Handle(), win.SW_MINIMIZE)
	if !tray.hidden || win.IsWindowVisible(window.Handle()) {
		t.Fatal("minimizing did not move the window to the notification area")
	}
	tray.restore()
	if tray.hidden || !win.IsWindowVisible(window.Handle()) || win.IsIconic(window.Handle()) {
		t.Fatal("opening from the notification area did not restore the window")
	}
}

func TestMinimizeAndRestoreWindowVisibility(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	window, err := walk.NewMainWindow()
	if err != nil {
		t.Fatal(err)
	}
	defer window.Dispose()
	if err := window.SetLayout(walk.NewVBoxLayout()); err != nil {
		t.Fatal(err)
	}
	visible := false
	tray := &desktopTray{window: window, setVisible: func(value bool) error {
		visible = value
		return nil
	}}
	window.BoundsChanged().Attach(tray.minimized)

	window.Show()
	win.ShowWindow(window.Handle(), win.SW_MINIMIZE)
	if !visible || !tray.hidden || win.IsWindowVisible(window.Handle()) {
		t.Fatal("minimizing did not hide the window and show the icon")
	}
	tray.restore()
	if visible || tray.hidden || !win.IsWindowVisible(window.Handle()) || win.IsIconic(window.Handle()) {
		t.Fatal("restoring did not show the window and remove the notification icon")
	}
}
