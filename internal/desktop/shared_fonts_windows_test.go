package desktop

import (
	"runtime"
	"testing"
	"unsafe"

	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

// fontAlive reports whether a control's font handle is still a GDI font.
func fontAlive(hwnd win.HWND) (win.HFONT, bool) {
	font := win.HFONT(win.SendMessage(hwnd, win.WM_GETFONT, 0, 0))
	var lf win.LOGFONT
	return font, font != 0 && win.GetObject(win.HGDIOBJ(font), unsafe.Sizeof(lf), unsafe.Pointer(&lf)) != 0
}

// Closing a window with a table (the remote folder browser) must leave the
// fonts of the other windows alone. It used to dispose walk's shared fonts,
// so the pair editor and main window fell back to the bold System font.
func TestClosingABrowserKeepsOtherWindowsFonts(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	var owner *walk.MainWindow
	var label *walk.Label
	var button *walk.PushButton
	if err := (ui.MainWindow{AssignTo: &owner, Font: desktopFont, Layout: ui.VBox{}, Children: []ui.Widget{
		ui.Label{AssignTo: &label, Text: "Direction"},
		ui.PushButton{AssignTo: &button, Text: "Browse…"},
	}}).Create(); err != nil {
		t.Fatal(err)
	}
	defer owner.Dispose()
	// A walk Label draws through a child static control.
	text := win.GetWindow(label.Handle(), win.GW_CHILD)
	if text == 0 {
		text = label.Handle()
	}
	before, ok := fontAlive(text)
	if !ok {
		t.Fatalf("the label has no font to begin with: %v", before)
	}

	for i := 0; i < 2; i++ {
		var browser *walk.Dialog
		var table *walk.TableView
		l := newLedger(func(int, int) ledgerCell { return ledgerCell{text: "folder"} })
		if err := (ui.Dialog{AssignTo: &browser, Font: desktopFont, Layout: ui.VBox{}, Children: []ui.Widget{
			ui.TableView{AssignTo: &table, Columns: []ui.TableViewColumn{{Title: "Name"}}, StyleCell: l.styleCell},
		}}).Create(owner); err != nil {
			t.Fatal(err)
		}
		l.attach(table)
		browser.Dispose()
	}

	for name, hwnd := range map[string]win.HWND{"label": text, "button": button.Handle()} {
		font, ok := fontAlive(hwnd)
		if !ok || font != before {
			t.Fatalf("%s font changed after the browser closed: %v -> %v (alive %v)", name, before, font, ok)
		}
	}
}
