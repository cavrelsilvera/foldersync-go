package desktop

import (
	"fmt"
	"strings"
	"time"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

type desktopTray struct {
	window          *walk.MainWindow
	setVisible      func(bool) error
	hidden          bool
	reopenMaximized bool
	notify          *walk.NotifyIcon
	look            trayLook
	icons           map[trayIconKey]*walk.Icon // every state and frame for look
	status          trayStatus
	frame           int
	ticker          *time.Ticker // runs only while syncing
	stopTicks       chan struct{}
	light           bool // the taskbar theme, read at start and on change
	// restoring wraps a return from the notification area, so the desktop
	// does not take walk's interim resize for the user's.
	restoring func(show func())
}

func installTray(window *walk.MainWindow, icon *walk.Icon) (*desktopTray, error) {
	notify, err := walk.NewNotifyIcon(window)
	if err != nil {
		return nil, err
	}
	installed := false
	defer func() {
		if !installed {
			notify.Dispose()
		}
	}()
	tray := &desktopTray{window: window, setVisible: notify.SetVisible}
	tray.notify, tray.light = notify, taskbarIsLight()
	watchSettings(window, tray.settingChanged)
	if !tray.updateIcon() {
		if err := notify.SetIcon(icon); err != nil {
			return nil, err
		}
	}
	tray.status.tip = "FolderSync"
	if err := notify.SetToolTip(tray.status.tip); err != nil {
		return nil, err
	}
	actions := []struct {
		label string
		run   func()
	}{
		{"Open FolderSync", tray.restore},
		{"Quit", func() { tray.restore(); window.Close() }},
	}
	for _, command := range actions {
		action := walk.NewAction()
		if err := action.SetText(command.label); err != nil {
			return nil, err
		}
		action.Triggered().Attach(command.run)
		if err := notify.ContextMenu().Actions().Add(action); err != nil {
			return nil, err
		}
	}
	notify.MouseUp().Attach(func(_, _ int, button walk.MouseButton) {
		if button == walk.LeftButton {
			tray.restore()
		}
	})
	window.BoundsChanged().Attach(tray.minimized)
	window.Disposing().Attach(func() {
		notify.Dispose()
		tray.stopTurning()
		disposeIcons(tray.icons)
	})
	installed = true
	return tray, nil
}

func (t *desktopTray) minimized() {
	if t.hidden || !win.IsIconic(t.window.Handle()) {
		return
	}
	t.hide()
}

func (t *desktopTray) hide() bool {
	t.updateIcon()
	// Keep the window accessible if the notification area is unavailable.
	if err := t.setVisible(true); err != nil {
		return false
	}
	t.hidden = true
	t.window.SetVisible(false)
	return true
}

func (t *desktopTray) restore() {
	if t.hidden {
		if t.restoring != nil {
			t.restoring(t.show)
		} else {
			t.show()
		}
		t.hidden = false
		t.setVisible(false)
	}
	win.SetForegroundWindow(t.window.Handle())
}

func (d *desktop) startTray() (*walk.Icon, *desktopTray, error) {
	// rsrc assigns ID 1 to the manifest and ID 2 to the icon group.
	icon, err := walk.NewIconFromResourceId(2)
	if err != nil {
		return nil, nil, fmt.Errorf("could not load the FolderSync icon: %w", err)
	}
	if err := d.window.SetIcon(icon); err != nil {
		icon.Dispose()
		return nil, nil, err
	}
	tray, err := installTray(d.window, icon)
	if err != nil {
		message, _, _ := strings.Cut(err.Error(), "\n")
		d.app.Log("", "warn", "notification area unavailable: "+message)
	}
	return icon, tray, nil
}

// updateIcon draws the icons for the taskbar's current DPI and theme, once
// per change, and shows the one for the current state.
func (t *desktopTray) updateIcon() bool {
	if t.notify == nil {
		return false
	}
	look := trayLook{dpi: taskbarDPI(), light: t.light}
	if t.icons != nil && look == t.look {
		return true
	}
	icons, err := renderIcons(look)
	if err != nil {
		return false
	}
	old := t.icons
	t.look, t.icons = look, icons
	t.showFrame()
	disposeIcons(old)
	return true
}

// sync runs f on the window's thread.
func (t *desktopTray) sync(f func()) { t.window.Synchronize(f) }

// settingChanged follows the theme and DPI broadcasts Windows sends to
// top-level windows.
func (t *desktopTray) settingChanged(msg uint32, area string) {
	if msg == win.WM_SETTINGCHANGE {
		if area != "ImmersiveColorSet" {
			return
		}
		t.light = taskbarIsLight()
		appsDark = windowsAppsDark()
	}
	t.updateIcon()
}

// watchSettings passes WM_SETTINGCHANGE, WM_DPICHANGED and WM_DISPLAYCHANGE
// to changed, then on to walk's own handling.
func watchSettings(window *walk.MainWindow, changed func(msg uint32, area string)) {
	hwnd := window.Handle()
	var previous uintptr
	proc := windows.NewCallback(func(h win.HWND, msg uint32, wParam, lParam uintptr) uintptr {
		result := win.CallWindowProc(previous, h, msg, wParam, lParam)
		switch msg {
		case win.WM_SETTINGCHANGE:
			area := ""
			if lParam != 0 {
				area = windows.UTF16PtrToString(*(**uint16)(unsafe.Pointer(&lParam)))
			}
			changed(msg, area)
		case win.WM_DPICHANGED, win.WM_DISPLAYCHANGE:
			changed(msg, "")
		}
		return result
	})
	previous = win.SetWindowLongPtr(hwnd, win.GWLP_WNDPROC, proc)
}

// show brings the hidden window back at the size and place it had.
func (t *desktopTray) show() {
	h := t.window.Handle()
	var placement win.WINDOWPLACEMENT
	placement.Length = uint32(unsafe.Sizeof(placement))
	saved := win.GetWindowPlacement(h, &placement)
	show := int32(win.SW_RESTORE)
	if t.reopenMaximized {
		show = win.SW_MAXIMIZE
		t.reopenMaximized = false
	}
	win.ShowWindow(h, show)
	t.window.SetVisible(true)
	// walk lays out a window shown again with its minimized size and grows
	// it only to the layout minimum: put the normal bounds back.
	if saved && !win.IsZoomed(h) {
		placement.ShowCmd = win.SW_SHOWNORMAL
		win.SetWindowPlacement(h, &placement)
	}
}
