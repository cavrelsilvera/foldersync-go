package desktop

import (
	"fmt"
	"os"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

const pairStatusColumn = 4

// pairStatusColor uses the transfer palette so a pair's state reads at a glance.
func pairStatusColor(state string) (walk.Color, bool) {
	switch state {
	case "Syncing", "Auto-syncing":
		return primaryInk, true
	case "Queued":
		return mutedText, true
	case disabledState:
		return inactiveInk, true
	case "Delete approval needed", unavailableState:
		return warningInk, true
	case "Needs attention":
		return errorInk, true
	case "Last run finished":
		return successInk, true
	}
	return 0, false
}

func (d *desktop) openLocalFolder(path string) {
	info, err := os.Stat(path)
	if err != nil {
		d.report(fmt.Errorf("could not open local folder %q: %w", path, err))
		return
	}
	if !info.IsDir() {
		d.report(fmt.Errorf("%q is no longer a folder", path))
		return
	}
	folder, err := windows.UTF16PtrFromString(path)
	if err != nil {
		d.report(fmt.Errorf("could not open local folder %q: %w", path, err))
		return
	}
	if !win.ShellExecute(d.window.Handle(), nil, folder, nil, nil, win.SW_SHOWNORMAL) {
		d.report(fmt.Errorf("Windows could not open local folder %q", path))
	}
}
