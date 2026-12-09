package platform

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

var (
	kernel32          = windows.NewLazySystemDLL("kernel32.dll")
	procAttachConsole = kernel32.NewProc("AttachConsole")
	procAllocConsole  = kernel32.NewProc("AllocConsole")
)

func reopenStd() {
	if f, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
		os.Stdout, os.Stderr = f, f
	}
	if f, err := os.OpenFile("CONIN$", os.O_RDONLY, 0); err == nil {
		os.Stdin = f
	}
}

var ownConsole bool

// Console connects a windowless program to a console so commands can print.
// It uses the console of the calling terminal, or opens one when alloc is set.
func Console(alloc bool) {
	if r, _, _ := procAttachConsole.Call(^uintptr(0)); r != 0 {
		reopenStd()
		return
	}
	if alloc && !ownConsole {
		if r, _, _ := procAllocConsole.Call(); r != 0 {
			ownConsole = true
			reopenStd()
		}
	}
}

// Pause keeps a console window that the program opened itself on screen.
func Pause() {
	if ownConsole {
		fmt.Print("\nPress Enter to close this window.")
		var b [1]byte
		os.Stdin.Read(b[:])
	}
}

// Alert shows an error box, because the windowless app has no console.
func Alert(msg string) {
	t, _ := windows.UTF16PtrFromString(msg)
	c, _ := windows.UTF16PtrFromString("FolderSync")
	windows.MessageBox(0, t, c, windows.MB_OK|windows.MB_ICONERROR)
}
