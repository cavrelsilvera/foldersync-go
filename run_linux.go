package main

import (
	"fmt"
	"os"

	"foldersync/internal/core"
	"foldersync/internal/platform"
	"foldersync/internal/web"
)

const runDescription = "Open the local interface and tray (default)"
const alreadyRunning = "FolderSync is already running with this data folder. Open it from its tray icon or return to its browser tab"
const signInHelp = ""

func runInterface(app *core.App, options runOptions) error {
	srv, err := web.Start(app)
	if err != nil {
		return fmt.Errorf("cannot start the local interface: %w", err)
	}
	defer srv.Close()
	app.Start()

	open := func() {
		if err := platform.OpenBrowser(srv.URL()); err != nil {
			platform.Alert("Could not open the FolderSync browser page: " + err.Error())
			fmt.Fprintln(os.Stderr, err)
		}
	}
	if !options.noTray && platform.TrayAvailable() {
		open()
		runTray(open, app.SyncAll)
	} else {
		platform.Console(true)
		fmt.Println("FolderSync:", srv.URL())
		fmt.Println("Press Ctrl+C to quit.")
		platform.WaitForSignal()
	}
	return nil
}

// showRunning has nothing to bring forward: the interface is a browser tab.
func showRunning(string) bool { return false }
