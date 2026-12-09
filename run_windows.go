package main

import (
	"foldersync/internal/core"
	"foldersync/internal/desktop"
)

const runDescription = "Open the FolderSync desktop window (default)"
const alreadyRunning = "FolderSync is already open with this data folder. Return to its window or use the FolderSync icon in the notification area"
const signInHelp = "  --start-in-tray   Start FolderSync in the Windows notification area\n"

func runInterface(app *core.App, options runOptions) error {
	return desktop.Run(app, options.startInTray)
}

// showRunning brings the open FolderSync window for dir to the front.
func showRunning(dir string) bool { return desktop.ShowRunning(dir) }
