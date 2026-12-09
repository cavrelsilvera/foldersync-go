package desktop

import (
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

func TestSignInCommandPreservesPathsAndTrayOption(t *testing.T) {
	exe := `C:\Program Files\FolderSync\foldersync.exe`
	dir := `C:\Users\Example User\FolderSync Data\`
	command, err := signInCommand(exe, dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := windows.DecomposeCommandLine(command)
	want := []string{exe, "--start-in-tray", "--data-dir", dir}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("startup command parsed as %q, want %q: %v", got, want, err)
	}
	if _, err := signInCommand(exe, `C:\`+strings.Repeat("x", 260)); err == nil {
		t.Fatal("an overlong Windows startup command was accepted")
	}
}

func TestTrayCanStartWithoutShowingTheMainWindow(t *testing.T) {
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
	iconVisible := false
	tray := &desktopTray{window: window, setVisible: func(visible bool) error {
		iconVisible = visible
		return nil
	}}
	if !tray.hide() || !iconVisible || win.IsWindowVisible(window.Handle()) {
		t.Fatal("startup in the tray exposed the main window")
	}
	tray.restore()
	if iconVisible || !win.IsWindowVisible(window.Handle()) {
		t.Fatal("the tray did not reopen the main window")
	}
}
