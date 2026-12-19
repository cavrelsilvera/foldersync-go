// Package desktop implements the Windows interface with native controls.
package desktop

import (
	"fmt"
	"runtime"
	"slices"
	"time"

	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

// The resource file carries the manifest, the icon, and the Windows version
// information (product name, version, OriginalFilename foldersync.exe).
//go:generate go run github.com/josephspurrier/goversioninfo/cmd/goversioninfo@v1.7.0 -64 -o foldersync_windows_amd64.syso versioninfo.json

var desktopFont = ui.Font{Family: uiFamily, PointSize: 10}

const (
	folderPairsTab = iota
	transfersTab
	connectionsTab
	activityTab
	settingsTab
)

const skipInSyncAllTip = "Exclude this pair when you click Sync all. You can still use Sync selected, and automatic sync follows the pair's setting."

const (
	disabledState   = "Inactive"
	disableTip      = "Stop all syncing and folder monitoring for this pair until you set it to Active again."
	enableToSyncTip = "Set this pair to Active to sync it"
)

// Pause all stops the folder monitor.
const monitorPausedState = "Paused by Pause all"

type desktop struct {
	tray          *desktopTray // nil without a notification area
	closeAction   string       // what the close button does; empty asks
	editorSize    walk.Size    // pair editor size, at 96 DPI
	closeChoice   *walk.ComboBox
	fontChoice    *walk.ComboBox
	themeChoice   *walk.ComboBox
	font          string   // interface font in use
	fonts         []string // interface fonts this computer has
	userClose     bool                    // the close button, Alt+F4 or the taskbar asked to close
	endingSession bool                    // Windows is shutting down or signing out
	runEstimates  map[string]*runEstimate // running syncs, for their percentage and time left
	app           *core.App
	window        *walk.MainWindow
	tabs          *navRail
	state         *walk.Label
	pause         *walk.PushButton

	monitor                    folderMonitor
	webdavChoice, sftpChoice   *walk.RadioButton
	webdavSection, sftpSection *walk.Composite
	ftpChoice                  *walk.RadioButton
	ftpSection                 *walk.Composite
	networkChoice              *walk.RadioButton
	networkSection             *walk.Composite
	add, syncAll               *walk.PushButton
	cards                      pairCards
	pairs                      []core.PairView
	model                      pairModel
	connection                 connectionPage
	sftp                       sftpPage
	ftp                        ftpPage
	network                    networkPage
	activity                  activityPage
	transfers                  transferPage
	logKeep                    *walk.NumberEdit
	settingsStatus             *walk.Label
	localSync                  map[string]*localChangeTrigger
	ready                      bool
	startMaximized             bool
	layout                     layoutState
}

type pairRow struct {
	id    string
	cells [6]string
}

type pairModel struct {
	walk.TableModelBase
	rows []pairRow
}

func (m *pairModel) RowCount() int             { return len(m.rows) }
func (m *pairModel) Value(row, column int) any { return m.rows[row].cells[column] }

func Run(app *core.App, startInTray bool) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	d, err := createDesktop(app)
	if err != nil {
		return err
	}
	icon, tray, err := d.startTray()
	if err != nil {
		d.window.Dispose()
		return err
	}
	defer icon.Dispose()
	defer d.window.Dispose()
	defer d.monitor.stop()
	defer markInstance(d.window, app.Dir)()
	watchActivation(d.window, func() { d.showFromElsewhere(tray) })
	d.watchClose()

	handle := d.window.Handle()
	refresh := windows.NewCallback(func(hwnd uintptr, _ uint32, _ uintptr, _ uint32) uintptr {
		if uintptr(d.window.Handle()) == hwnd {
			d.tick()
		}
		return 0
	})
	timer := win.SetTimer(handle, 1, 1000, refresh)
	if timer == 0 {
		return fmt.Errorf("could not start the desktop status timer")
	}
	defer win.KillTimer(handle, timer)
	app.StartWithAutomaticSync(time.Minute)
	d.tray = tray
	if tray != nil {
		tray.restoring = d.returnFromTray
	}
	shownInTray := startInTray && tray != nil && tray.hide()
	if shownInTray {
		tray.reopenMaximized = d.startMaximized
	} else {
		d.window.Show()
		if d.startMaximized {
			win.ShowWindow(d.window.Handle(), win.SW_MAXIMIZE)
		}
	}
	if code := d.window.Run(); code != 0 {
		return fmt.Errorf("the FolderSync window exited with code %d", code)
	}
	return nil
}

func createDesktop(app *core.App) (*desktop, error) {
	d := &desktop{app: app}
	d.font = useInterfaceFont(app.Config().InterfaceFont)
	d.fonts = availableFonts()
	d.connection.owner, d.activity.owner, d.sftp.owner, d.transfers.owner = d, d, d, d
	d.ftp.owner, d.network.owner = d, d
	d.transfers.sort = startOrder
	useTheme(app.Config())
	d.tabs = &navRail{changed: d.tabChanged}
	// Build pages in rail order; page() records each title.
	pages := []ui.Widget{
		d.tabs.page(d.pairsPage()), d.tabs.page(d.transfers.page()), d.tabs.page(d.connectionsPage()),
		d.tabs.page(d.activity.page()), d.tabs.page(d.settingsPage()),
		ui.Composite{Layout: ui.HBox{MarginsZero: true}, Background: ui.SolidColorBrush{Color: base300},
			MinSize: ui.Size{Height: 1}, MaxSize: ui.Size{Height: 1}},
		ui.Composite{Layout: ui.HBox{Margins: ui.Margins{Left: 24, Top: 8, Right: 16, Bottom: 8}, Spacing: 8}, Children: []ui.Widget{
			ui.Label{AssignTo: &d.state, NoPrefix: true, TextColor: mutedText},
			ui.HSpacer{},
			ui.PushButton{AssignTo: &d.pause, Text: "Pause all", MinSize: ui.Size{Width: 104}, OnClicked: d.toggleSyncPaused,
				ToolTipText: "Pause active transfers, scheduled syncs, and local change monitoring."},
		}},
	}
	window := ui.MainWindow{
		AssignTo:   &d.window,
		Title:      "FolderSync " + core.Version,
		Visible:    false,
		Font:       desktopFont,
		Background: ui.SolidColorBrush{Color: base200},
		Size:       ui.Size{Width: minimumWindowWidth, Height: minimumWindowHeight},
		MinSize:    ui.Size{Width: minimumWindowWidth, Height: minimumWindowHeight},
		Layout:     ui.HBox{MarginsZero: true, SpacingZero: true},
		Children: []ui.Widget{
			d.tabs.widget(),
			ui.Composite{Background: ui.SolidColorBrush{Color: base100}, Layout: ui.VBox{MarginsZero: true, SpacingZero: true}, Children: pages,
				StretchFactor: 1000}, // walk drops a capped item's share; take it all here
		},
	}
	if err := window.Create(); err != nil {
		return nil, fmt.Errorf("cannot create the FolderSync window: %w", err)
	}
	d.tabs.attach(d.window)
	d.cards.attach()
	d.transfers.ledger.sorted = func() (int, bool) { return d.transfers.sort.Column, d.transfers.sort.Descending }
	d.transfers.ledger.attach(d.transfers.table)
	d.transfers.table.ColumnClicked().Attach(d.transfers.sortBy)
	d.activity.ledger.attach(d.activity.table)
	d.webdavChoice.SetChecked(true)
	d.applyStyle()
	themeForm(d.window)
	followDPI(d.window, func() {
		d.tabs.fitHeader()
		d.applyStyle()
		d.fitWidth()
	})
	var err error
	d.startMaximized, err = d.restoreWindowLayout()
	if err != nil {
		app.Log("", "warn", "could not restore the window layout: "+err.Error())
	}
	d.window.Disposing().Attach(func() {
		d.logLocalRemovals()
		if err := d.saveWindowLayout(); err != nil {
			app.Log("", "warn", "could not save the window layout: "+err.Error())
		}
	})
	d.closeChoice.SetCurrentIndex(max(0, slices.Index(closeActions, d.closeAction)))
	d.ready = true
	d.logKeep.SetValue(float64(app.LogInfo().KeepDays))
	d.connection.selectProfile("")
	d.sftp.selectProfile("")
	d.ftp.selectProfile("")
	d.network.selectProfile("")
	d.refresh()
	d.layout.maximized = d.startMaximized
	d.noteSize()
	d.window.BoundsChanged().Attach(d.boundsChanged)
	d.window.Starting().Attach(func() { d.window.Synchronize(d.fitOnce) })
	if !d.hasNASConnection() {
		d.tabs.SetCurrentIndex(connectionsTab)
	}
	d.window.Closing().Attach(func(canceled *bool, reason walk.CloseReason) {
		if d.closeToTray() {
			*canceled = true
			return
		}
		if d.connection.job.active || d.sftp.job.active || d.ftp.job.active || d.network.job.active || d.activity.job.active {
			*canceled = true
			return
		}
		for _, pair := range d.app.PairViews() {
			if pair.Status.Running || pair.Status.Queued {
				*canceled = !confirm(d.window, "Stop syncing?", "Closing FolderSync stops the current sync and clears queued runs.")
				return
			}
		}
	})
	return d, nil
}

func (d *desktop) settingsPage() ui.TabPage {
	return ui.TabPage{Title: "Settings", Layout: ui.VBox{Margins: pageMargins, Spacing: 16}, Children: []ui.Widget{
		ui.GroupBox{Title: "Windows sign-in", Layout: ui.HBox{Margins: pageMargins, Spacing: 12}, Children: []ui.Widget{
			ui.PushButton{Text: "Startup settings…", OnClicked: d.editSignIn},
			ui.Label{Text: "Choose whether FolderSync opens in the tray at sign-in.", TextColor: mutedText},
			ui.HSpacer{},
		}},
		d.closeSettingGroup(),
		d.appearanceGroup(),
		ui.GroupBox{Title: "Activity history", Layout: ui.HBox{Margins: pageMargins, Spacing: 8}, Children: []ui.Widget{
			ui.Label{Text: "Keep archived logs for"},
			ui.NumberEdit{AssignTo: &d.logKeep, MinValue: 0, MaxValue: 3650, MinSize: ui.Size{Width: 82}, MaxSize: ui.Size{Width: 90}},
			ui.Label{Text: "days (0 keeps all)", TextColor: mutedText},
			ui.HSpacer{Size: 4},
			ui.PushButton{Text: "Save retention", Font: primaryFont, OnClicked: d.saveLogKeep},
			ui.HSpacer{},
		}},
		d.aboutGroup(),
		ui.Label{AssignTo: &d.settingsStatus, NoPrefix: true},
		ui.VSpacer{},
	}}
}

// Theme choices in menu order, and their labels.
var (
	themes      = []string{"", config.ThemeDark, config.ThemeSystem, config.ThemeSchedule}
	themeLabels = []string{"Light", "Dark", "Match Windows", "Day and night (by time)"}
)

// clockChoices lists the times of day in 30-minute steps as 15:04, plus
// extra when it falls between them, with their 12-hour labels.
func clockChoices(extra ...string) (values, labels []string) {
	for m := 0; m < 24*60; m += 30 {
		values = append(values, fmt.Sprintf("%02d:%02d", m/60, m%60))
	}
	for _, v := range extra {
		if !slices.Contains(values, v) {
			values = append(values, v)
		}
	}
	slices.Sort(values)
	for _, v := range values {
		t, _ := time.Parse("15:04", v)
		labels = append(labels, t.Format("3:04 PM"))
	}
	return values, labels
}

// appearanceGroup picks the theme and the interface font. The theme switches
// the open windows at once; the font applies when FolderSync starts again.
func (d *desktop) appearanceGroup() ui.GroupBox {
	cfg := d.app.Config()
	lightFrom, darkFrom := cfg.ThemeTimes()
	clocks, clockLabels := clockChoices(lightFrom, darkFrom)
	var lightChoice, darkChoice *walk.ComboBox
	var times *walk.Composite
	saved := func(what string, err error) {
		if err != nil {
			d.settingsStatus.SetText(err.Error())
			return
		}
		d.settingsStatus.SetText(what + " saved.")
		d.followTheme()
	}
	saveTimes := func() {
		if d.ready {
			saved("Theme times", d.app.SetThemeTimes(clocks[max(0, lightChoice.CurrentIndex())],
				clocks[max(0, darkChoice.CurrentIndex())]))
		}
	}
	return ui.GroupBox{Title: "Appearance", Layout: ui.Grid{Columns: 3, Margins: pageMargins, Spacing: 12}, Children: []ui.Widget{
		ui.Label{Text: "Theme"},
		ui.ComboBox{AssignTo: &d.themeChoice, Model: themeLabels, CurrentIndex: max(0, slices.Index(themes, cfg.Theme)),
			MinSize: ui.Size{Width: 260},
			OnCurrentIndexChanged: func() {
				theme := themes[max(0, d.themeChoice.CurrentIndex())]
				times.SetVisible(theme == config.ThemeSchedule)
				if d.ready {
					saved("Theme", d.app.SetTheme(theme))
				}
			}},
		ui.Label{Text: "Match Windows follows the app mode in Windows color settings.", TextColor: mutedText},
		ui.Label{},
		ui.Composite{AssignTo: &times, Visible: cfg.Theme == config.ThemeSchedule, ColumnSpan: 2,
			Layout: ui.HBox{MarginsZero: true, Spacing: 12}, Children: []ui.Widget{
				ui.Label{Text: "Light from"},
				ui.ComboBox{AssignTo: &lightChoice, Model: clockLabels, CurrentIndex: slices.Index(clocks, lightFrom),
					OnCurrentIndexChanged: saveTimes},
				ui.Label{Text: "Dark from"},
				ui.ComboBox{AssignTo: &darkChoice, Model: clockLabels, CurrentIndex: slices.Index(clocks, darkFrom),
					OnCurrentIndexChanged: saveTimes},
				ui.Label{Text: "Uses this computer's clock.", TextColor: mutedText},
				ui.HSpacer{},
			}},
		ui.Label{Text: "Interface font"},
		ui.ComboBox{AssignTo: &d.fontChoice, Model: d.fonts, CurrentIndex: max(0, slices.Index(d.fonts, d.font)),
			MinSize: ui.Size{Width: 260},
			OnCurrentIndexChanged: func() {
				if d.ready {
					err := d.app.SetInterfaceFont(d.fonts[max(0, d.fontChoice.CurrentIndex())])
					if err == nil {
						d.settingsStatus.SetText("Interface font saved. It applies the next time FolderSync starts.")
						return
					}
					d.settingsStatus.SetText(err.Error())
				}
			}},
		ui.Label{Text: "Fonts already on this computer. A new font applies the next time FolderSync starts.",
			TextColor: mutedText},
	}}
}

// followTheme switches the open windows to the palette the theme asks for now.
func (d *desktop) followTheme() { followTheme(d.app.Config()) }

func (d *desktop) saveLogKeep() {
	if err := d.app.SetLogKeep(int(d.logKeep.Value())); err != nil {
		d.settingsStatus.SetText(err.Error())
		return
	}
	d.settingsStatus.SetText("Log retention saved.")
}

func (d *desktop) tabChanged() {
	if !d.ready {
		return
	}
	switch d.tabs.CurrentIndex() {
	case transfersTab:
		d.transfers.refresh()
	case activityTab:
		d.activity.refresh(d.activity.loaded) // reread only when the log grew
	}
}

// connectionsPage switches between the WebDAV and SFTP forms with two radio
// buttons. A nested tab widget would take Ctrl+Tab from the rail.
func (d *desktop) connectionsPage() ui.TabPage {
	webdav, sftp, ftp, network := d.connection.page(), d.sftp.page(), d.ftp.page(), d.network.page()
	show := func(sftpShown bool) func() { return func() { d.showProtocol(sftpShown) } }
	section := ui.VBox{MarginsZero: true, Spacing: 12}
	return ui.TabPage{Title: "Connections", Layout: ui.VBox{Margins: pageMargins, Spacing: 12}, Children: []ui.Widget{
		ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 16}, Children: []ui.Widget{
			ui.Label{Text: "Protocol", TextColor: mutedText},
			ui.RadioButton{AssignTo: &d.webdavChoice, Text: "WebDAV over HTTPS", OnClicked: show(false)},
			ui.RadioButton{AssignTo: &d.sftpChoice, Text: "SFTP", OnClicked: show(true)},
			ui.RadioButton{AssignTo: &d.ftpChoice, Text: "FTP with TLS", OnClicked: func() { d.showSection(d.ftpSection) }},
			ui.RadioButton{AssignTo: &d.networkChoice, Text: "Network folder", OnClicked: func() { d.showSection(d.networkSection) }},
			ui.HSpacer{},
		}},
		ui.Composite{AssignTo: &d.webdavSection, Layout: section, Children: webdav.Children, StretchFactor: 1},
		ui.Composite{AssignTo: &d.sftpSection, Layout: section, Children: sftp.Children, Visible: false, StretchFactor: 1},
		ui.Composite{AssignTo: &d.ftpSection, Layout: section, Children: ftp.Children, Visible: false, StretchFactor: 1},
		ui.Composite{AssignTo: &d.networkSection, Layout: section, Children: network.Children, Visible: false, StretchFactor: 1},
	}}
}

func (d *desktop) pairsPage() ui.TabPage {
	d.cards.owner = d
	children := []ui.Widget{
		ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 8}, MaxSize: ui.Size{Height: 36}, Children: []ui.Widget{
			ui.PushButton{AssignTo: &d.add, Text: "Add pair…", OnClicked: func() { d.editPair(config.Pair{}) }},
			ui.HSpacer{},
			ui.PushButton{AssignTo: &d.syncAll, Text: "Sync all", Font: primaryFont, OnClicked: func() { d.app.SyncAll(); d.refresh() }},
		}},
	}
	return ui.TabPage{Title: "Folder pairs", Layout: ui.VBox{Margins: pageMargins, Spacing: 12}, Children: append(children, d.cards.widgets()...)}
}

func (d *desktop) refresh() {
	if !d.ready {
		return
	}
	d.logLocalRemovals()
	d.pairs = d.app.PairViews()
	paused := d.app.SyncPaused()
	if paused {
		d.monitor.stop()
	} else {
		d.monitor.reconcile(d.pairs)
		d.syncLocalChanges(paused)
	}
	rows := make([]pairRow, 0, len(d.pairs))
	available, running, queued := 0, 0, 0
	for _, pair := range d.pairs {
		st := pair.Status
		if st.Running {
			running++
		}
		if st.Queued {
			queued++
		}
		if !pair.Paused && !pair.Disabled && !st.NeedsConfirm && !st.Running && !st.Queued && !st.AuthFailed {
			available++
		}
		state := pairState(st)
		if pair.Disabled {
			state = disabledState
		}
		monitor := d.monitor.watches[pair.ID].label()
		if paused && pair.MonitorLocal && !pair.Disabled {
			monitor = monitorPausedState
		}
		rows = append(rows, pairRow{pair.ID, [6]string{pair.Name, pair.Local, pair.Remote, directionName(pair.Direction), state, monitor}})
	}
	d.model.rows = rows
	state := fmt.Sprintf("%d folder pairs", len(rows))
	if len(rows) == 1 {
		state = "1 folder pair"
	}
	if running > 0 || queued > 0 {
		state = fmt.Sprintf("%d syncing, %d queued", running, queued)
	}
	if paused {
		state = fmt.Sprintf("All syncing paused, %d queued", queued)
		if running > 0 {
			state = "Pausing current sync…"
		}
	}
	label, tip := "Pause all", "Pause active transfers, scheduled syncs, and local change monitoring."
	if paused {
		label, tip = "Resume all", "Continue queued work and restart automatic sync and local change monitoring."
	}
	if d.pause.Text() != label {
		d.pause.SetText(label)
		d.pause.SetToolTipText(tip)
	}
	d.state.SetText(state)
	d.add.SetEnabled(d.hasNASConnection())
	d.syncAll.SetEnabled(available > 0 && !paused)
	if d.tray != nil {
		d.tray.setStatus(trayStatusFor(d.pairs, paused, d.trayActivityNow()))
	}
	d.updateSelection()
}

func (d *desktop) toggleSyncPaused() {
	resuming := d.app.SyncPaused()
	d.app.SetSyncPaused(!resuming)
	if resuming {
		// The folder monitor is off while paused, so changes made meanwhile went unseen.
		for _, pair := range d.pairs {
			if pair.MonitorLocal {
				d.app.SyncLocalChanges(pair.ID)
			}
		}
	}
	d.refresh()
	if d.tabs.CurrentIndex() == transfersTab {
		d.transfers.refresh()
	}
}

func (d *desktop) hasNASConnection() bool {
	cfg := d.app.Config()
	return cfg.Server.URL != "" || cfg.SFTP.Address != "" || len(cfg.Connections) > 0
}

func (d *desktop) logLocalRemovals() {
	for _, pair := range d.pairs {
		if watch := d.monitor.watches[pair.ID]; watch != nil {
			watch.drainRemovals(func(name string) {
				d.app.Log(pair.Name, "info", "detected local deletion: "+name)
			})
			if watch.notificationsLost.Swap(false) {
				d.app.Log(pair.Name, "warn", "the local folder changed too quickly to log every removal; the next sync will recheck the folder")
			}
		}
	}
}

func (d *desktop) selected() (core.PairView, bool) {
	i := d.cards.current
	if i >= 0 && i < len(d.pairs) {
		return d.pairs[i], true
	}
	return core.PairView{}, false
}

// updateSelection refreshes the cards' texts and action states.
func (d *desktop) updateSelection() {
	if !d.ready {
		return
	}
	labels := map[string]string{}
	for _, profile := range d.app.ConnectionSummaries() {
		labels[profile.Protocol+"\x00"+profile.ID] = profile.Label()
	}
	paused := d.app.SyncPaused()
	now := time.Now()
	views := make([]pairCardView, len(d.pairs))
	ids := make([]string, len(d.pairs))
	for i, pair := range d.pairs {
		ids[i] = pair.ID
		views[i] = cardView(pair, d.model.rows[i], d.monitor.watches[pair.ID], labels[pair.Protocol()+"\x00"+pair.ConnectionID], paused)
		if status, ok := d.runStatus(pair, views[i].state, now); ok {
			views[i].state = status
		}
	}
	empty := "Add a folder pair to start syncing."
	if !d.hasNASConnection() {
		empty = "Set up the server connection, then add a folder pair."
	}
	d.cards.update(views, ids, empty)
}

func (d *desktop) clearChangeNotice() {
	if pair, ok := d.selected(); ok {
		if watch := d.monitor.watches[pair.ID]; watch != nil {
			watch.changed.Store(false)
			d.refresh()
		}
	}
}

func pairState(s core.PairStatus) string {
	switch {
	case s.Running && s.Automatic:
		return "Auto-syncing"
	case s.Running:
		return "Syncing"
	case s.Queued:
		return "Queued"
	case s.NeedsConfirm:
		return "Delete approval needed"
	case !s.RetryAt.IsZero():
		return unavailableState
	case s.LastError != "":
		return "Needs attention"
	case !s.LastEnd.IsZero():
		return "Last run finished"
	default:
		return "Ready"
	}
}

func pairDetail(p core.PairView) string {
	state := pairState(p.Status)
	if p.Disabled {
		state = "Inactive: this pair does not sync until you set it to Active."
	}
	if p.Disabled {
		// keep the inactive line
	} else if !p.Status.RetryAt.IsZero() && !p.Status.Running && !p.Status.Queued {
		state = unavailableState + ": " + retryText(p.Status, time.Now()) + "\r\n" + errorText(p.Status) + "\r\nDetails: " + p.Status.LastError
	} else if p.Status.LastError != "" && !p.Status.Running && !p.Status.Queued {
		state = errorText(p.Status) + "\r\nDetails: " + p.Status.LastError
	} else if !p.Status.LastEnd.IsZero() && !p.Status.Running && !p.Status.Queued {
		sum := p.Status.Summary
		label := "Last run"
		if p.Status.Automatic {
			label = "Last automatic run"
		}
		state = fmt.Sprintf("%s %s: %d uploaded, %d downloaded, %d moved to trash, %d conflicts, %d warnings",
			label, p.Status.LastEnd.Local().Format(core.DayClockLayout), sum.Uploaded, sum.Downloaded,
			sum.DeletedLocal+sum.DeletedRemote, sum.Conflicts, sum.Warnings)
	}
	inclusion := "Included in Sync all"
	if p.Paused {
		inclusion = "Skipped in Sync all"
	}
	if p.Status.Summary.DeletesDeferred {
		state += "\r\nDeletions are waiting for a manual sync."
	}
	if p.AutoSync {
		inclusion += ", automatic sync on"
	}
	if p.OneWayMode == config.ModeUploadOnce {
		inclusion += ", upload once"
	}
	protocol := "WebDAV over HTTPS"
	switch p.Protocol() {
	case config.ProtocolSFTP:
		protocol = "SFTP"
	case config.ProtocolFTP:
		protocol = "FTP with TLS"
	case config.ProtocolNetwork:
		protocol = "network folder"
	}
	return p.Local + "\r\nRemote " + p.Remote + " via " + protocol + "\r\n" + state + "\r\n" + inclusion
}

var directions = []string{config.DirUpload, config.DirDownload, config.DirTwoWay}
var directionLabels = []string{"Upload only", "Download only", "Two-way"}

func directionName(direction string) string {
	if i := slices.Index(directions, direction); i >= 0 {
		return directionLabels[i]
	}
	return direction
}

func (d *desktop) editSelected() {
	if pair, ok := d.selected(); ok {
		d.editPair(pair.Pair)
	}
}

func (d *desktop) removeSelected() {
	if pair, ok := d.selected(); ok &&
		confirm(d.window, "Remove folder pair?", "Remove "+pair.Name+" from FolderSync? Files in both folders will stay in place.") {
		d.report(d.app.DeletePair(pair.ID))
		d.refresh()
	}
}

func (d *desktop) toggleIncluded() {
	if pair, ok := d.selected(); ok {
		d.report(d.app.SetPaused(pair.ID, !pair.Paused))
		d.refresh()
	}
}

func (d *desktop) toggleDisabled() {
	pair, ok := d.selected()
	if !ok {
		return
	}
	if !pair.Disabled && d.busy(pair.ID) && !confirmDisable(d.window, pair.Name) {
		return
	}
	d.report(d.app.SetDisabled(pair.ID, !pair.Disabled))
	d.refresh()
}

// busy reports whether a pair is syncing or queued.
func (d *desktop) busy(id string) bool {
	for _, pair := range d.app.PairViews() {
		if pair.ID == id {
			return pair.Status.Running || pair.Status.Queued
		}
	}
	return false
}

func confirmDisable(owner walk.Form, name string) bool {
	return confirm(owner, "Set folder pair inactive?", name+" is syncing or waiting to sync. Setting it inactive stops that sync; "+
		"partly transferred files continue when you set the pair to Active and sync again.")
}

func (d *desktop) syncSelected(allow bool) {
	if pair, ok := d.selected(); ok {
		question := "Continue and move the affected files to trash?"
		if pair.DeletePermanently {
			question = "Continue and permanently delete the affected files? They will not go to .fsync-trash and cannot be recovered."
		}
		if allow && !confirm(d.window, "Allow deletes for this sync?", pair.Status.LastError+"\n\n"+question) {
			return
		}
		d.report(d.app.SyncNow(pair.ID, allow))
		d.refresh()
	}
}

func (d *desktop) report(err error) {
	if err != nil {
		walk.MsgBox(d.window, "FolderSync", err.Error(), walk.MsgBoxIconWarning)
	}
}

func confirm(owner walk.Form, title, text string) bool {
	return walk.MsgBox(owner, title, text, walk.MsgBoxYesNo|walk.MsgBoxIconWarning|walk.MsgBoxDefButton2) == walk.DlgCmdYes
}

// uiJob returns results on the UI thread. The owning window keeps itself open
// while the job is active, so a callback never updates disposed controls.
type uiJob struct{ active bool }

func (j *uiJob) start(owner walk.Form, work func() func()) {
	j.active = true
	go func() {
		complete := work()
		owner.Synchronize(func() {
			j.active = false
			complete()
		})
	}()
}

// showProtocol swaps the WebDAV and SFTP forms. Hiding first keeps the
// window from laying out both forms at once and growing to fit them.
func (d *desktop) showProtocol(sftp bool) {
	if sftp {
		d.showSection(d.sftpSection)
	} else {
		d.showSection(d.webdavSection)
	}
}

// showSection shows one protocol form and hides the others first.
func (d *desktop) showSection(shown *walk.Composite) {
	for _, section := range []*walk.Composite{d.webdavSection, d.sftpSection, d.ftpSection, d.networkSection} {
		if section != shown {
			section.SetVisible(false)
		}
	}
	shown.SetVisible(true)
}

// tick runs once a second, also while the window is hidden in the
// notification area: local change detection depends on it.
func (d *desktop) tick() {
	d.refresh()
	d.saveLayoutIfChanged()
	d.fitOnce()
	d.followTheme()
	d.layout.settled = true
	if d.window.Visible() {
		switch d.tabs.CurrentIndex() {
		case transfersTab:
			d.transfers.refresh()
		case activityTab:
			d.activity.refresh(true)
		}
	}
}

const unavailableState = "Server unavailable"

// retryText says when FolderSync checks the server again, such as
// "retrying in 2 min (last tried 12:41 PM)".
func retryText(s core.PairStatus, now time.Time) string {
	wait := s.RetryAt.Sub(now)
	when := "retrying now"
	switch {
	case wait >= 90*time.Second:
		when = fmt.Sprintf("retrying in %d min", int((wait+30*time.Second)/time.Minute))
	case wait > time.Second:
		when = fmt.Sprintf("retrying in %d s", int(wait.Round(time.Second)/time.Second))
	}
	return fmt.Sprintf("%s (last tried %s)", when, s.RetryTried.Local().Format(core.ShortClockLayout))
}

func (d *desktop) retrySelected() {
	if pair, ok := d.selected(); ok {
		if err := d.app.RetryNow(pair.ID); err != nil {
			walk.MsgBox(d.window, "FolderSync", err.Error(), walk.MsgBoxIconWarning)
		}
		d.refresh()
	}
}

// errorText is the last error in plain words when FolderSync knows it.
func errorText(s core.PairStatus) string {
	if s.ErrorText != "" {
		return s.ErrorText
	}
	return s.LastError
}
