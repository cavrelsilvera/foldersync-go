package platform

import (
	"os"
	"os/exec"
)

func OpenBrowser(url string) error { return exec.Command("xdg-open", url).Start() }

// Console does nothing on Linux; the terminal is already attached.
func Console(alloc bool) {}

// Pause does nothing on Linux.
func Pause() {}

// TrayAvailable reports whether a desktop session can show a tray icon.
func TrayAvailable() bool {
	return os.Getenv("DBUS_SESSION_BUS_ADDRESS") != "" && (os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != "")
}

// Alert does nothing on Linux; errors go to the terminal.
func Alert(msg string) {}
