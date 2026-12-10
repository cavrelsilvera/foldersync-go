package desktop

import (
	"slices"

	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

// What the window's close button does.
const (
	closeAsk      = ""
	closeMinimize = "minimize"
	closeExit     = "exit"
)

var closeActions = []string{closeAsk, closeMinimize, closeExit}
var closeLabels = []string{"Ask every time", "Minimize to the notification area", "Exit FolderSync"}

const (
	wmQueryEndSession = 0x0011
	wmEndSession      = 0x0016
)

// watchClose marks a close the user asked for with the close button, Alt+F4
// or the taskbar, and a close Windows makes when it shuts down or signs out.
// Other closes (the tray's Quit, tests) exit as before.
func (d *desktop) watchClose() {
	hwnd := d.window.Handle()
	var previous uintptr
	proc := windows.NewCallback(func(h win.HWND, msg uint32, wParam, lParam uintptr) uintptr {
		switch {
		case msg == win.WM_SYSCOMMAND && wParam&0xFFF0 == win.SC_CLOSE:
			d.userClose = true
		case msg == wmQueryEndSession || msg == wmEndSession:
			d.endingSession = true
		}
		return win.CallWindowProc(previous, h, msg, wParam, lParam)
	})
	previous = win.SetWindowLongPtr(hwnd, win.GWLP_WNDPROC, proc)
}

// closeToTray decides what a user close does. True keeps FolderSync
// running: the window went to the notification area or the user canceled.
func (d *desktop) closeToTray() bool {
	user := d.userClose && !d.endingSession
	d.userClose = false
	if !user {
		return false
	}
	action := d.closeAction
	if action == closeAsk {
		var keep bool
		action, keep = d.askClose()
		if keep {
			return true
		}
	}
	if action != closeMinimize {
		return false
	}
	if d.tray == nil || !d.tray.hide() {
		win.ShowWindow(d.window.Handle(), win.SW_MINIMIZE)
	}
	return true
}

// askClose shows the close question. keep is true when the user canceled.
func (d *desktop) askClose() (action string, keep bool) {
	var dialog *walk.Dialog
	var minimize, exit, cancel *walk.PushButton
	var remember *walk.CheckBox
	action = ""
	err := ui.Dialog{
		Title: "Close FolderSync", AssignTo: &dialog, Font: desktopFont,
		Layout:        ui.VBox{Margins: ui.Margins{Left: 16, Top: 14, Right: 16, Bottom: 14}, Spacing: 12},
		DefaultButton: &minimize, CancelButton: &cancel,
		Children: []ui.Widget{
			ui.Label{Text: "Keep FolderSync running in the notification area? Syncing and folder monitoring continue there.", NoPrefix: true},
			ui.CheckBox{AssignTo: &remember, Text: "Don't ask again (you can change this later in Settings)"},
			ui.Composite{Layout: ui.HBox{MarginsZero: true}, Children: []ui.Widget{
				ui.HSpacer{},
				ui.PushButton{AssignTo: &minimize, Text: "Minimize to tray", OnClicked: func() { action = closeMinimize; dialog.Accept() }},
				ui.PushButton{AssignTo: &exit, Text: "Exit", OnClicked: func() { action = closeExit; dialog.Accept() }},
				ui.PushButton{AssignTo: &cancel, Text: "Cancel", OnClicked: func() { dialog.Cancel() }},
			}},
		},
	}.Create(d.window)
	if err != nil {
		return closeExit, false
	}
	themeForm(dialog)
	defer dialog.Dispose()
	if d.tray == nil {
		minimize.SetText("Minimize")
	}
	placeDialogOnOwnerMonitor(dialog, d.window)
	if dialog.Run() != walk.DlgCmdOK || action == "" {
		return "", true
	}
	if remember.Checked() {
		d.setCloseAction(action)
	}
	return action, false
}

// setCloseAction stores the choice with the window layout.
func (d *desktop) setCloseAction(action string) {
	d.closeAction = action
	if d.closeChoice != nil {
		d.closeChoice.SetCurrentIndex(max(0, slices.Index(closeActions, action)))
	}
	if err := d.saveWindowLayout(); err != nil {
		d.app.Log("", "warn", "could not save the close button setting: "+err.Error())
	}
}

func (d *desktop) closeSettingGroup() ui.GroupBox {
	return ui.GroupBox{Title: "When I close the window", Layout: ui.HBox{Margins: pageMargins, Spacing: 12}, Children: []ui.Widget{
		ui.ComboBox{AssignTo: &d.closeChoice, Model: closeLabels, CurrentIndex: 0, MinSize: ui.Size{Width: 260},
			OnCurrentIndexChanged: func() {
				if d.ready {
					d.setCloseAction(closeActions[max(0, d.closeChoice.CurrentIndex())])
					d.settingsStatus.SetText("Close button setting saved.")
				}
			}},
		ui.Label{Text: "The close button and Alt+F4. Quit in the tray menu always exits.", TextColor: mutedText},
		ui.HSpacer{},
	}}
}
