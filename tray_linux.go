package main

import (
	"fyne.io/systray"
)

// runTray shows the tray icon and blocks until the user picks Quit.
func runTray(openPage, syncAllPairs func()) {
	systray.Run(func() {
		systray.SetIcon(trayIcon())
		systray.SetTooltip("FolderSync")
		systray.SetOnTapped(openPage)
		open := systray.AddMenuItem("Open FolderSync", "Show status and settings")
		syncAll := systray.AddMenuItem("Sync all now", "Run all included folder pairs now")
		systray.AddSeparator()
		quit := systray.AddMenuItem("Quit", "Stop FolderSync in this session")
		go func() {
			for {
				select {
				case <-open.ClickedCh:
					openPage()
				case <-syncAll.ClickedCh:
					syncAllPairs()
				case <-quit.ClickedCh:
					systray.Quit()
					return
				}
			}
		}()
	}, func() {})
}
