package desktop

import (
	"slices"
	"strings"
	"syscall"
	"unsafe"

	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"
	"github.com/lxn/win"

	"foldersync/internal/config"
)

// The interface typeface, chosen in Settings. Only fonts Windows already has
// are used: nothing is bundled or installed. useInterfaceFont sets these
// before the first window is built.
var (
	uiFamily, uiSemibold = "Segoe UI", "Segoe UI Semibold"
	uiStrongBold         bool // no semibold face: strong text is bold
)

// fontFaces maps a choice to its GDI family names, regular and semibold.
var fontFaces = map[string][2]string{
	"Segoe UI":          {"Segoe UI", "Segoe UI Semibold"},
	"Segoe UI Variable": {"Segoe UI Variable Text", "Segoe UI Variable Text Semibold"},
	"Bahnschrift":       {"Bahnschrift", "Bahnschrift SemiBold"},
	"Calibri":           {"Calibri", ""},
	"Tahoma":            {"Tahoma", ""},
	"Verdana":           {"Verdana", ""},
	"Arial":             {"Arial", ""},
	"Inter":             {"Inter", "Inter SemiBold"},
	"Noto Sans":         {"Noto Sans", "Noto Sans SemiBold"},
	"Source Sans 3":     {"Source Sans 3", "Source Sans 3 SemiBold"},
	"IBM Plex Sans":     {"IBM Plex Sans", "IBM Plex Sans SemiBold"},
	"Open Sans":         {"Open Sans", "Open Sans SemiBold"},
}

var procGetTextFace = syscall.NewLazyDLL("gdi32.dll").NewProc("GetTextFaceW")

// fontInstalled reports whether GDI has face itself rather than a substitute.
func fontInstalled(face string) bool {
	var lf win.LOGFONT
	name, err := syscall.UTF16FromString(face)
	if face == "" || err != nil || len(name) > len(lf.LfFaceName) {
		return false
	}
	lf.LfHeight = -13
	copy(lf.LfFaceName[:], name)
	font := win.CreateFontIndirect(&lf)
	if font == 0 {
		return false
	}
	defer win.DeleteObject(win.HGDIOBJ(font))
	dc := win.CreateCompatibleDC(0)
	defer win.DeleteDC(dc)
	old := win.SelectObject(dc, win.HGDIOBJ(font))
	defer win.SelectObject(dc, old)
	buf := make([]uint16, len(lf.LfFaceName))
	procGetTextFace.Call(uintptr(dc), uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
	return strings.EqualFold(syscall.UTF16ToString(buf), face)
}

// availableFonts lists the interface fonts this computer has, in menu order.
func availableFonts() []string {
	var fonts []string
	for _, name := range config.InterfaceFonts {
		if fontInstalled(fontFaces[name][0]) {
			fonts = append(fonts, name)
		}
	}
	if !slices.Contains(fonts, config.DefaultInterfaceFont) {
		fonts = append([]string{config.DefaultInterfaceFont}, fonts...)
	}
	return fonts
}

// useInterfaceFont switches the typeface for windows built from now on and
// returns the font in use. An unknown or missing font falls back to Segoe UI.
func useInterfaceFont(name string) string {
	faces, ok := fontFaces[name]
	if !ok || !fontInstalled(faces[0]) {
		name, faces = config.DefaultInterfaceFont, fontFaces[config.DefaultInterfaceFont]
	}
	uiFamily, uiSemibold, uiStrongBold = faces[0], faces[1], false
	if !fontInstalled(faces[1]) {
		uiSemibold, uiStrongBold = faces[0], true
	}
	desktopFont = ui.Font{Family: uiFamily, PointSize: 10}
	titleFont = ui.Font{Family: titleFamily(), PointSize: 16, Bold: uiStrongBold}
	primaryFont = ui.Font{Family: uiSemibold, PointSize: 10, Bold: uiStrongBold}
	sectionFont = ui.Font{Family: uiSemibold, PointSize: 11, Bold: uiStrongBold}
	captionFont = ui.Font{Family: uiFamily, PointSize: 9}
	return name
}

// strongStyle is the style that makes uiSemibold strong.
func strongStyle() walk.FontStyle {
	if uiStrongBold {
		return walk.FontBold
	}
	return 0
}
