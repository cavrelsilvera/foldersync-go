package desktop

import (
	"hash/fnv"
	"path/filepath"
	"strings"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

// A second launch with the same data folder finds the open window by a
// property that names its data folder, asks it to come forward, and exits.

const (
	mainWindowClass = `\o/ Walk_MainWindow_Class \o/` // walk's main window class
	instanceProp    = "FolderSync.DataFolder"
)

var (
	user32                       = windows.NewLazySystemDLL("user32.dll")
	procFindWindowEx             = user32.NewProc("FindWindowExW")
	procSetProp                  = user32.NewProc("SetPropW")
	procGetProp                  = user32.NewProc("GetPropW")
	procRemoveProp               = user32.NewProc("RemovePropW")
	procAllowSetForegroundWindow = user32.NewProc("AllowSetForegroundWindow")
	activateMessage              = win.RegisterWindowMessage(windows.StringToUTF16Ptr("FolderSync.ShowWindow"))
)

// folderTag identifies a data folder in a window property. Zero means none.
func folderTag(dir string) uintptr {
	h := fnv.New32a()
	h.Write([]byte(strings.ToLower(filepath.Clean(dir))))
	return uintptr(h.Sum32() | 1)
}

// markInstance tags the window with its data folder and returns the cleanup.
func markInstance(window *walk.MainWindow, dir string) func() {
	hwnd := uintptr(window.Handle())
	name := uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(instanceProp)))
	procSetProp.Call(hwnd, name, folderTag(dir))
	return func() { procRemoveProp.Call(hwnd, name) }
}

// ShowRunning brings forward the FolderSync window that uses dir, also when
// it is minimized or in the notification area. It reports whether it found one.
func ShowRunning(dir string) bool {
	class := uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(mainWindowClass)))
	name := uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(instanceProp)))
	tag := folderTag(dir)
	var hwnd uintptr
	for {
		hwnd, _, _ = procFindWindowEx.Call(0, hwnd, class, 0)
		if hwnd == 0 {
			return false
		}
		if value, _, _ := procGetProp.Call(hwnd, name); value == tag {
			break
		}
	}
	var pid uint32
	win.GetWindowThreadProcessId(win.HWND(hwnd), &pid)
	procAllowSetForegroundWindow.Call(uintptr(pid))
	return win.PostMessage(win.HWND(hwnd), activateMessage, 0, 0) != 0
}

// showFromElsewhere restores the window when another launch asks for it.
func (d *desktop) showFromElsewhere(tray *desktopTray) {
	if tray != nil && tray.hidden {
		tray.restore()
		return
	}
	hwnd := d.window.Handle()
	if win.IsIconic(hwnd) {
		win.ShowWindow(hwnd, win.SW_RESTORE)
	}
	win.SetForegroundWindow(hwnd)
}

// watchActivation calls show when the activation message arrives.
func watchActivation(window *walk.MainWindow, show func()) {
	hwnd := window.Handle()
	var previous uintptr
	proc := windows.NewCallback(func(h win.HWND, msg uint32, wParam, lParam uintptr) uintptr {
		if msg == activateMessage {
			show()
			return 0
		}
		return win.CallWindowProc(previous, h, msg, wParam, lParam)
	})
	previous = win.SetWindowLongPtr(hwnd, win.GWLP_WNDPROC, proc)
}
