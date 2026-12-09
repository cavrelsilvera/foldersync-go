package desktop

import (
	"syscall"

	"github.com/lxn/win"
	"golang.org/x/sys/windows/registry"
)

// trayLook is what the tray icon depends on.
type trayLook struct {
	dpi   int
	light bool // the taskbar uses the light theme
}

// taskbarIsLight reads the theme Windows uses for the taskbar. It runs at
// start and when Windows announces a theme change, never on a timer.
var taskbarIsLight = func() bool {
	key, err := registry.OpenKey(registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer key.Close()
	light, _, err := key.GetIntegerValue("SystemUsesLightTheme")
	return err == nil && light == 1
}

// taskbarDPI returns the DPI of the taskbar, where the tray icon is drawn.
func taskbarDPI() int {
	dpi := 96
	if taskbar := win.FindWindow(syscall.StringToUTF16Ptr("Shell_TrayWnd"), nil); taskbar != 0 {
		if d := int(win.GetDpiForWindow(taskbar)); d > 0 {
			dpi = d
		}
	}
	return dpi
}
