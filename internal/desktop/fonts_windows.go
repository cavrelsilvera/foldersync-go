package desktop

import (
	"embed"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The app's typeface. Inter is carried in the exe and registered for this
// process only (AddFontMemResourceEx): nothing is installed or written. If
// Windows refuses it, the app falls back to Segoe UI. These two names are
// the one place the typeface is chosen.
var uiFamily, uiSemibold = loadUIFonts()

//go:embed fonts/Inter-Regular.ttf fonts/Inter-SemiBold.ttf
var interFonts embed.FS

var procAddFontMemResourceEx = windows.NewLazySystemDLL("gdi32.dll").NewProc("AddFontMemResourceEx")

// interData keeps the font bytes alive for the life of the process.
var interData [][]byte

func loadUIFonts() (family, semibold string) {
	for _, name := range []string{"fonts/Inter-Regular.ttf", "fonts/Inter-SemiBold.ttf"} {
		data, err := interFonts.ReadFile(name)
		if err != nil || len(data) == 0 {
			return "Segoe UI", "Segoe UI Semibold"
		}
		var installed uint32
		handle, _, _ := procAddFontMemResourceEx.Call(uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), 0, uintptr(unsafe.Pointer(&installed)))
		if handle == 0 || installed == 0 {
			return "Segoe UI", "Segoe UI Semibold"
		}
		interData = append(interData, data)
	}
	// The static SemiBold file is its own family for GDI.
	return "Inter", "Inter SemiBold"
}
