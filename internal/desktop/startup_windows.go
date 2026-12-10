package desktop

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const signInRunKey = `Software\Microsoft\Windows\CurrentVersion\Run`
const signInEntry = "FolderSyncTray"

func (d *desktop) editSignIn() {
	current, err := readSignInCommand()
	if err != nil {
		d.report(fmt.Errorf("could not read Windows startup settings: %w", err))
		return
	}
	exe, err := os.Executable()
	if err != nil {
		d.report(err)
		return
	}
	command, commandErr := signInCommand(exe, d.app.Dir)
	description := "FolderSync opens in the notification area and checks pairs with automatic sync enabled."
	if current != "" && current != command {
		description += "\r\nSave with this option checked to use this copy of FolderSync at sign-in."
	}
	var dialog *walk.Dialog
	var enabled *walk.CheckBox
	var save, cancel *walk.PushButton
	var status *walk.TextEdit
	view := ui.Dialog{
		AssignTo: &dialog, Title: "Windows startup", Font: desktopFont, DefaultButton: &save, CancelButton: &cancel,
		MinSize: ui.Size{Width: 660, Height: 250}, Layout: ui.VBox{Spacing: 12},
		Children: []ui.Widget{
			ui.CheckBox{AssignTo: &enabled, Text: "Launch FolderSync in the tray when I sign in to Windows", Checked: current != "", Alignment: ui.AlignHNearVCenter},
			ui.TextEdit{AssignTo: &status, ReadOnly: true, VScroll: true, Text: description},
			ui.Composite{Layout: ui.HBox{MarginsZero: true}, Children: []ui.Widget{
				ui.HSpacer{},
				ui.PushButton{AssignTo: &cancel, Text: "Cancel", OnClicked: func() { dialog.Cancel() }},
				ui.PushButton{AssignTo: &save, Text: "Save", OnClicked: func() {
					next := ""
					if enabled.Checked() {
						if commandErr != nil {
							status.SetText(commandErr.Error())
							return
						}
						next = command
					}
					if next != current {
						if err := writeSignInCommand(next); err != nil {
							status.SetText("Could not save Windows startup settings.\r\n" + err.Error())
							return
						}
					}
					dialog.Accept()
				}},
			}},
		},
	}
	if err := view.Create(d.window); err != nil {
		d.report(err)
		return
	}
	themeForm(dialog)
	defer dialog.Dispose()
	placeDialogOnOwnerMonitor(dialog, d.window)
	dialog.Run()
}

func signInCommand(exe, dataDir string) (string, error) {
	if !filepath.IsAbs(exe) || !filepath.IsAbs(dataDir) {
		return "", errors.New("Windows startup needs absolute paths for FolderSync and its data folder.")
	}
	command := windows.ComposeCommandLine([]string{exe, "--start-in-tray", "--data-dir", dataDir})
	encoded, err := windows.UTF16FromString(command)
	if err != nil {
		return "", err
	}
	if len(encoded)-1 > 260 {
		return "", errors.New("Windows startup needs a shorter path to the FolderSync executable or data folder.")
	}
	return command, nil
}

func readSignInCommand() (string, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, signInRunKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer key.Close()
	value, _, err := key.GetStringValue(signInEntry)
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	return value, err
}

func writeSignInCommand(command string) error {
	if command == "" {
		key, err := registry.OpenKey(registry.CURRENT_USER, signInRunKey, registry.SET_VALUE)
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		defer key.Close()
		err = key.DeleteValue(signInEntry)
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	key, _, err := registry.CreateKey(registry.CURRENT_USER, signInRunKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	return key.SetStringValue(signInEntry, command)
}
