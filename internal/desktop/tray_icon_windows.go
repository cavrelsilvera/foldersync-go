package desktop

import (
	"embed"
	"fmt"
	"image/png"
	"syscall"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	"golang.org/x/sys/windows/registry"
)

// The sync ring for the notification area: drawn solid up to 40 px,
// pre-rendered from C-sync-ring at 48 and 64. Dark ink suits a light
// taskbar, light ink a dark one.
//
//go:embed tray/*.png
var trayFiles embed.FS

var traySizes = []int{16, 20, 24, 32, 40, 48, 64}

// trayLook is what the tray icon depends on.
type trayLook struct {
	dpi   int
	light bool // the taskbar uses the light theme
}

// traySize returns the embedded size for a small icon at dpi.
func traySize(dpi int) int {
	want := scalePixels(16, dpi)
	for _, size := range traySizes {
		if size >= want {
			return size
		}
	}
	return traySizes[len(traySizes)-1]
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

// trayIcon builds the tray icon for a look.
func trayIcon(look trayLook) (*walk.Icon, error) {
	ink := "light"
	if look.light {
		ink = "dark"
	}
	f, err := trayFiles.Open(fmt.Sprintf("tray/tray-%s-%d.png", ink, traySize(look.dpi)))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		return nil, err
	}
	return walk.NewIconFromImageForDPI(img, look.dpi)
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
