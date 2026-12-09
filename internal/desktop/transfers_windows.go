package desktop

import (
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"time"
	"unsafe"

	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"
	"github.com/lxn/win"

	"foldersync/internal/core"
)

type transferPage struct {
	owner          *desktop
	table          *walk.TableView
	summary        *walk.Label
	caption        *walk.Label
	mode           *walk.ComboBox
	overview       transferMeter
	empty, details *walk.Composite
	emptyTitle     *walk.Label
	emptyHint      *walk.Label
	emptyShown     bool
	mark           *walk.CustomWidget
	detailName     *walk.Label
	detailValues   [6]*walk.Label // From, To, Pair, Elapsed, Resumed from, Error
	detailLabels   [6]*walk.Label
	copyPath       *walk.PushButton
	clear          *walk.PushButton
	cleared        map[uint64]bool // finished files removed from the list
	model          transferModel
	ledger         *ledger
	views          []core.TransferView
	rates          map[uint64]int64
	sampled        time.Time
	sort           transferSort
	resort         bool // the next render sorts the whole list again
	selectedLocal  string
}

const (
	detailFrom = iota
	detailTo
	detailPair
	detailElapsed
	detailResumed
	detailError
)

var detailCaptions = [6]string{"From", "To", "Pair", "Elapsed", "Resumed from", "Error"}

type transferRowKey struct {
	id uint64
}

// Transfer table columns.
const (
	transferFileColumn = iota
	transferDirectionColumn
	transferSizeColumn
	transferSpeedColumn
	transferTimeColumn
	transferStatusColumn
)

type transferRow struct {
	key      transferRowKey
	cells    [6]string // File, Direction, Size, Speed, Time left, Status
	name     string
	parent   string
	pair     string
	inFlight bool
	progress int
	tone     transferTone
	details  [6]string
	local    string  // full path on this computer
	size     int64   // bytes, for sorting
	speed    int64   // bytes per second; -1 when not measured
	eta      float64 // seconds left; -1 when unknown
}

type transferModel struct {
	walk.TableModelBase
	rows []transferRow
}

func (m *transferModel) RowCount() int             { return len(m.rows) }
func (m *transferModel) Value(row, column int) any { return m.rows[row].cells[column] }

func (p *transferPage) page() ui.TabPage {
	p.overview.height, p.overview.showPercent = 20, true
	p.ledger = newLedger(p.cell)
	var details []ui.Widget
	for i := range detailCaptions {
		details = append(details,
			ui.Label{AssignTo: &p.detailLabels[i], Text: detailCaptions[i], TextColor: mutedText, Row: i + 1, Column: 0,
				MinSize: ui.Size{Width: 96}, MaxSize: ui.Size{Width: 96}},
			ui.Label{AssignTo: &p.detailValues[i], NoPrefix: true, EllipsisMode: ui.EllipsisPath, Row: i + 1, Column: 1, ColumnSpan: 2,
				StretchFactor: 100})
	}
	details = append(details,
		ui.Composite{Row: 0, Column: 0, ColumnSpan: 3, Layout: ui.HBox{MarginsZero: true, Spacing: 12}, Children: []ui.Widget{
			ui.Label{AssignTo: &p.detailName, NoPrefix: true, Font: primaryFont},
			ui.HSpacer{},
			ui.PushButton{AssignTo: &p.copyPath, Text: "Copy path", OnClicked: p.copySelectedPath,
				ToolTipText: "Copy the full path of this file on this computer."},
		}})
	return ui.TabPage{Title: "Transfers", Layout: ui.VBox{Margins: pageMargins, Spacing: 4}, Children: []ui.Widget{
		ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 12}, Children: []ui.Widget{
			ui.Composite{Layout: ui.VBox{MarginsZero: true, Spacing: 2}, Children: []ui.Widget{
				ui.Label{AssignTo: &p.summary, NoPrefix: true, Font: titleFont, TextColor: contentInk},
				ui.Label{AssignTo: &p.caption, NoPrefix: true, TextColor: mutedText},
			}},
			ui.HSpacer{},
			ui.PushButton{AssignTo: &p.clear, Text: "Clear completed", Enabled: false, OnClicked: p.clearFinished,
				ToolTipText: "Remove finished and failed files from this list. The activity log keeps them."},
			ui.ComboBox{AssignTo: &p.mode, Model: []string{"Live transfers", "Recent results"}, CurrentIndex: 0,
				MinSize: ui.Size{Width: 150}, OnCurrentIndexChanged: func() {
					if p.owner.ready {
						p.render(time.Now(), nil)
					}
				}},
		}},
		ui.VSpacer{Size: 4},
		p.overview.widget(),
		ui.TableView{
			AssignTo: &p.table, Model: &p.model, ColumnsSizable: true, StyleCell: p.ledger.styleCell,
			CustomHeaderHeight: systemHeaderHeight(), MinSize: ui.Size{Height: 170}, StretchFactor: 10,
			LastColumnStretched: true, OnCurrentIndexChanged: p.updateSelection,
			Columns: []ui.TableViewColumn{
				{Title: "File", Width: 320},
				{Title: "Direction", Width: 190},
				{Title: "Size", Width: 170},
				{Title: "Speed", Width: 96, Alignment: ui.AlignFar},
				{Title: "Time left", Width: 84, Alignment: ui.AlignFar},
				{Title: "Status", Width: 190},
			},
		},
		ui.Composite{AssignTo: &p.empty, Visible: false, StretchFactor: 10, Layout: ui.VBox{Spacing: 6}, Children: []ui.Widget{
			ui.VSpacer{},
			ui.CustomWidget{AssignTo: &p.mark, PaintPixels: p.paintMark, PaintMode: ui.PaintBuffered, InvalidatesOnResize: true,
				MinSize: ui.Size{Height: 56}, MaxSize: ui.Size{Height: 56}},
			ui.Label{AssignTo: &p.emptyTitle, NoPrefix: true, Font: sectionFont, TextColor: contentInk, TextAlignment: ui.AlignCenter},
			ui.Label{AssignTo: &p.emptyHint, NoPrefix: true, TextColor: mutedText, TextAlignment: ui.AlignCenter},
			ui.VSpacer{},
		}},
		ui.Composite{AssignTo: &p.details, Layout: ui.Grid{Columns: 3, Margins: ui.Margins{Top: 8, Bottom: 4}, Spacing: 4},
			MaxSize: ui.Size{Height: 200}, Children: details},
	}}
}

// cell describes one Transfers cell for the ledger.
func (p *transferPage) cell(i, col int) ledgerCell {
	if i < 0 || i >= len(p.model.rows) {
		return ledgerCell{}
	}
	row := p.model.rows[i]
	switch col {
	case transferFileColumn:
		return ledgerCell{text: row.name, sub: row.parent}
	case transferDirectionColumn:
		return ledgerCell{text: row.cells[col], sub: row.pair}
	case transferStatusColumn:
		if row.inFlight {
			return ledgerCell{bar: true, value: row.progress, ink: row.tone.color()}
		}
		return ledgerCell{text: row.cells[col], ink: row.tone.color()}
	case transferSpeedColumn, transferTimeColumn:
		return ledgerCell{text: row.cells[col], ink: mutedTextIf(row.cells[col] == "—")}
	}
	return ledgerCell{text: row.cells[col]}
}

func mutedTextIf(muted bool) walk.Color {
	if muted {
		return mutedText
	}
	return 0
}

// paintManifestMark draws the empty state's mark: a sheet with three ruled
// lines, the shape of an empty shipping manifest.
func paintManifestMark(canvas *walk.Canvas, bounds walk.Rectangle) error {
	dpi := canvas.DPI()
	width, height := scalePixels(44, dpi), scalePixels(52, dpi)
	fillRect(canvas, bounds, base100)
	sheet := walk.Rectangle{X: bounds.X + (bounds.Width-width)/2, Y: bounds.Y + (bounds.Height-height)/2, Width: width, Height: height}
	line := scalePixels(2, dpi)
	for _, edge := range []walk.Rectangle{
		{X: sheet.X, Y: sheet.Y, Width: sheet.Width, Height: line},
		{X: sheet.X, Y: sheet.Y + sheet.Height - line, Width: sheet.Width, Height: line},
		{X: sheet.X, Y: sheet.Y, Width: line, Height: sheet.Height},
		{X: sheet.X + sheet.Width - line, Y: sheet.Y, Width: line, Height: sheet.Height},
	} {
		fillRect(canvas, edge, base300)
	}
	inset := scalePixels(9, dpi)
	for i, share := range []int{100, 100, 60} {
		y := sheet.Y + scalePixels(14+i*10, dpi)
		rule := walk.Rectangle{X: sheet.X + inset, Y: y, Width: (sheet.Width - 2*inset) * share / 100, Height: line}
		ink := base300
		if i == 0 {
			ink = primaryInk
		}
		fillRect(canvas, rule, ink)
	}
	return nil
}

func (p *transferPage) refresh() {
	views := p.owner.app.Transfers()
	now := time.Now()
	rates := transferRates(p.views, views, now.Sub(p.sampled))
	p.views, p.sampled, p.rates = views, now, rates
	p.render(now, rates)
}

func transferRates(previous, current []core.TransferView, elapsed time.Duration) map[uint64]int64 {
	if elapsed < 100*time.Millisecond || elapsed > 3*time.Second {
		return nil
	}
	oldBytes := make(map[uint64]int64, len(previous))
	for _, view := range previous {
		oldBytes[view.ID] = view.Bytes
	}
	rates := make(map[uint64]int64)
	for _, view := range current {
		if bytes, ok := oldBytes[view.ID]; ok && view.Finished.IsZero() {
			fresh := max(0, view.Bytes-max(bytes, view.ResumeBytes))
			rates[view.ID] = int64(float64(fresh) / elapsed.Seconds())
		}
	}
	return rates
}

func (p *transferPage) render(now time.Time, rates map[uint64]int64) {
	var selected transferRowKey
	if i := p.table.CurrentIndex(); i >= 0 && i < len(p.model.rows) {
		selected = p.model.rows[i].key
	}
	recentOnly := p.mode.CurrentIndex() == 1
	live, uploads, downloads := liveTransferRows(p.views, rates, now)
	heading, caption := "Transfers", ""
	rows := live
	switch {
	case recentOnly:
		rows = p.finishedRows(now)
		heading, caption = "Recent results", countFiles(len(rows))+" finished in this session"
	case uploads+downloads > 0:
		heading, caption = transferHeading(uploads, downloads), overviewStats(p.views, p.rates)
		rows = append(live, p.finishedRows(now)...) // finished files below
	default:
		for _, pair := range p.owner.pairs {
			if pair.Status.Running {
				heading, caption = "Syncing "+pair.Name, "Checking files; nothing to transfer yet"
				break
			}
			if pair.Status.Queued {
				heading = "A sync is queued"
			}
		}
		rows = p.finishedRows(now)
		if len(rows) > 0 && caption == "" {
			caption = "Showing recent results"
		}
	}
	if !recentOnly && p.owner.app.SyncPaused() {
		heading, caption = "Syncing is paused", "Click Resume all to continue"
		if uploads+downloads > 0 {
			heading = "Pausing active transfers"
		}
	}
	p.summary.SetText(heading)
	p.caption.SetText(caption)
	p.updateOverview(uploads, downloads, recentOnly)
	p.clear.SetEnabled(slices.ContainsFunc(rows, func(row transferRow) bool { return !row.inFlight }))
	p.updateRows(arrangeTransfers(p.model.rows, rows, p.sort, p.resort), selected)
	p.resort = false
	p.updateSelection()
	p.showEmpty(len(rows) == 0, recentOnly)
}

// showEmpty swaps the table for a centered message when there is nothing to list.
func (p *transferPage) showEmpty(empty, recentOnly bool) {
	if empty {
		title, hint := transferEmptyText(recentOnly, p.owner.app.SyncPaused())
		p.emptyTitle.SetText(title)
		p.emptyHint.SetText(hint)
	}
	// Visible() is false while the window is hidden, so track the state here.
	if p.emptyShown != empty {
		p.emptyShown = empty
		p.table.SetVisible(!empty)
		p.details.SetVisible(!empty)
		p.empty.SetVisible(empty)
	}
}

func transferEmptyText(recentOnly, paused bool) (title, hint string) {
	switch {
	case recentOnly:
		return "No recent results", "Files appear here after they finish uploading or downloading."
	case paused:
		return "Syncing is paused", "Click Resume all to continue queued work and automatic sync."
	default:
		return "Nothing is transferring right now", "Uploads and downloads appear here while a folder pair syncs."
	}
}

func countFiles(n int) string {
	if n == 1 {
		return "1 file"
	}
	return fmt.Sprintf("%d files", n)
}

// transferHeading is the page's one-sentence summary of what is moving.
func transferHeading(uploads, downloads int) string {
	switch {
	case uploads > 0 && downloads > 0:
		return fmt.Sprintf("Uploading %s and downloading %d", countFiles(uploads), downloads)
	case uploads > 0:
		return "Uploading " + countFiles(uploads)
	default:
		return "Downloading " + countFiles(downloads)
	}
}

// updateOverview shows the overall bar only while files are in flight.
func (p *transferPage) updateOverview(uploads, downloads int, recentOnly bool) {
	active := uploads+downloads > 0 && !recentOnly
	p.overview.control.SetVisible(active)
	if !active {
		return
	}
	tone := toneUpload
	switch {
	case p.owner.app.SyncPaused():
		tone = tonePaused
	case uploads == 0:
		tone = toneDownload
	}
	var total core.TransferView
	for _, view := range p.views {
		if view.Finished.IsZero() {
			total.Bytes += view.Bytes
			total.Size += view.Size
		}
	}
	p.overview.set(transferFraction(total), tone)
}

// overviewStats sums the files in flight: bytes moved, combined speed, and
// the time until the slowest file finishes at its current speed.
func overviewStats(views []core.TransferView, rates map[uint64]int64) string {
	var sent, size, speed int64
	var remaining float64
	measured, etaKnown := false, true
	for _, view := range views {
		if !view.Finished.IsZero() {
			continue
		}
		sent += view.Bytes
		size += view.Size
		rate, known := rates[view.ID]
		speed += rate
		measured = measured || known
		if view.Bytes < view.Size {
			if rate > 0 {
				remaining = max(remaining, float64(view.Size-view.Bytes)/float64(rate))
			} else {
				etaKnown = false
			}
		}
	}
	text := transferSize(sent) + " of " + transferSize(size)
	if measured {
		text += " at " + transferSize(speed) + "/s"
	}
	if measured && etaKnown && remaining > 0 {
		text += ", " + transferTime(remaining) + " left"
	}
	return text
}

func liveTransferRows(views []core.TransferView, rates map[uint64]int64, now time.Time) (rows []transferRow, uploads, downloads int) {
	for _, view := range views {
		if !view.Finished.IsZero() {
			continue
		}
		if view.Upload {
			uploads++
		} else {
			downloads++
		}
		rate, known := rates[view.ID]
		rows = append(rows, fileTransferRow(view, rate, known, now))
	}
	return rows, uploads, downloads
}

func recentTransferRows(views []core.TransferView, now time.Time) []transferRow {
	var rows []transferRow
	for _, view := range views {
		if !view.Finished.IsZero() {
			rows = append(rows, fileTransferRow(view, 0, false, now))
		}
	}
	return rows
}

func fileTransferRow(view core.TransferView, speed int64, measured bool, now time.Time) transferRow {
	local := filepath.Join(view.LocalRoot, filepath.FromSlash(view.File))
	remote := path.Join(view.RemoteRoot, view.File)
	source, destination := transferPaths(local, remote, view.Upload)
	finish := view.Finished
	if finish.IsZero() {
		finish = now
	}
	inFlight := view.Finished.IsZero()
	progress := transferFraction(view)
	eta, seconds := "—", -1.0
	if speed > 0 && view.Bytes < view.Size {
		seconds = float64(view.Size-view.Bytes) / float64(speed)
		eta = transferTime(seconds)
	}
	measuredSpeed := int64(-1)
	if measured {
		measuredSpeed = speed
	}
	size := transferSize(view.Size)
	if inFlight {
		size = transferSize(view.Bytes) + " of " + transferSize(view.Size)
	}
	direction := "Download"
	if view.Upload {
		direction = "Upload"
	}
	status := transferState(view)
	if !inFlight && view.Error == "" && !view.Stopped {
		status = "✓ " + status
	}
	if inFlight {
		status = transferPercent(progress)
	}
	if view.Queued {
		status, size = "Queued", transferSize(view.Size)
	}
	row := transferRow{
		key:   transferRowKey{id: view.ID},
		cells: [6]string{path.Base(view.File), direction, size, transferSpeed(speed, measured), eta, status},
		name:  path.Base(view.File), parent: transferParent(local, remote, view.Upload),
		pair: view.Pair, inFlight: inFlight, progress: progress, tone: transferToneOf(view), local: local,
		size: view.Size, speed: measuredSpeed, eta: seconds,
	}
	row.details[detailFrom], row.details[detailTo], row.details[detailPair] = source, destination, view.Pair
	row.details[detailElapsed] = transferTime(finish.Sub(view.Started).Seconds())
	if view.ResumeBytes > 0 {
		row.details[detailResumed] = fmt.Sprintf("byte %d (%s)", view.ResumeBytes, transferSize(view.ResumeBytes))
	}
	row.details[detailError] = view.Error
	return row
}

// transferParent is the folder the file comes from, shown under its name.
func transferParent(local, remote string, upload bool) string {
	if upload {
		return filepath.Dir(local)
	}
	return path.Dir(remote)
}

func transferPaths(local, remote string, upload bool) (string, string) {
	if upload {
		return local, remote
	}
	return remote, local
}

func transferSpeed(speed int64, measured bool) string {
	if !measured {
		return "—"
	}
	return transferSize(speed) + "/s"
}

func transferTime(seconds float64) string {
	if seconds >= 1000*60*60 {
		return "999+ h"
	}
	s := int64(max(0, seconds))
	if s == 0 && seconds > 0 {
		return "<1 s"
	}
	return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
}

func transferPercent(progress int) string {
	if progress == 0 {
		return "0%"
	}
	return fmt.Sprintf("%.1f%%", float64(progress)/10)
}

func (p *transferPage) updateRows(rows []transferRow, selected transferRowKey) {
	old := p.model.rows
	p.model.rows = rows
	p.ledger.fit(len(rows), transferRowHeight)
	if slices.EqualFunc(old, rows, func(a, b transferRow) bool { return a.key == b.key }) {
		for i, row := range rows {
			if old[i].cells != row.cells || old[i].progress != row.progress {
				p.model.PublishRowChanged(i)
			}
		}
		return
	}
	top := p.topRow()
	p.model.PublishRowsReset()
	// walk resets with LVSICF_NOINVALIDATEALL: repaint rows that moved.
	p.table.Invalidate()
	index := slices.IndexFunc(rows, func(row transferRow) bool { return row.key == selected })
	if index < 0 && len(rows) > 0 {
		index = 0
	}
	p.table.SetCurrentIndex(index)
	p.scrollTo(top)
}

// updateSelection fills the details panel for the selected file.
func (p *transferPage) updateSelection() {
	if p.details == nil || p.table == nil || p.detailName == nil {
		return
	}
	var row transferRow
	if i := p.table.CurrentIndex(); i >= 0 && i < len(p.model.rows) {
		row = p.model.rows[i]
	}
	p.detailName.SetText(row.name)
	p.selectedLocal = row.local
	p.copyPath.SetEnabled(row.local != "")
	for i, value := range row.details {
		visible := value != "" || i < detailResumed
		if p.detailValues[i].Text() != value {
			p.detailValues[i].SetText(value)
		}
		p.detailValues[i].SetVisible(visible)
		p.detailLabels[i].SetVisible(visible)
	}
	p.detailValues[detailError].SetTextColor(errorInk)
}

func (p *transferPage) copySelectedPath() {
	if p.selectedLocal != "" {
		if err := walk.Clipboard().SetText(p.selectedLocal); err != nil {
			p.owner.report(err)
		}
	}
}

func transferToneOf(view core.TransferView) transferTone {
	switch {
	case view.Stopped:
		return toneStopped
	case view.Error != "":
		return toneFailed
	case !view.Finished.IsZero():
		return toneDone
	case view.Upload:
		return toneUpload
	default:
		return toneDownload
	}
}

func transferState(view core.TransferView) string {
	action := "Download"
	if view.Upload {
		action = "Upload"
	}
	switch {
	case view.Stopped:
		return action + " stopped"
	case view.Error != "":
		return action + " failed"
	case !view.Finished.IsZero() && view.Upload:
		return "Uploaded"
	case !view.Finished.IsZero():
		return "Downloaded"
	case view.Size > 0 && view.Bytes == view.Size:
		return "Finalizing"
	case view.Upload:
		return "Uploading"
	default:
		return "Downloading"
	}
}

func transferFraction(view core.TransferView) int {
	if view.Size > 0 {
		return int(1000 * float64(view.Bytes) / float64(view.Size))
	}
	if !view.Finished.IsZero() && view.Error == "" {
		return 1000
	}
	return 0
}

func transferSize(bytes int64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%d B", bytes)
	}
	value := float64(bytes)
	for _, unit := range []string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"} {
		value /= 1024
		if value < 1024 {
			return fmt.Sprintf("%.1f %s", value, unit)
		}
	}
	return fmt.Sprintf("%d B", bytes)
}

// paintMark centers the mark on the widget; a buffered canvas reports the
// size of its memory bitmap, not of the widget.
func (p *transferPage) paintMark(canvas *walk.Canvas, _ walk.Rectangle) error {
	return paintManifestMark(canvas, p.mark.ClientBoundsPixels())
}

// sortBy applies a header click: a new column sorts ascending, the same
// column again reverses it.
func (p *transferPage) sortBy(col int) {
	if col < 0 {
		return
	}
	if p.sort.Column == col {
		p.sort.Descending = !p.sort.Descending
	} else {
		p.sort = transferSort{Column: col}
	}
	p.resort = true
	p.owner.layout.dirty = true
	p.table.Invalidate()
	p.render(time.Now(), p.rates)
}

// topRow and scrollTo keep the list where the user scrolled it when rows
// are added or removed.
func (p *transferPage) topRow() int {
	return int(win.SendMessage(p.listHandle(), win.LVM_GETTOPINDEX, 0, 0))
}

func (p *transferPage) scrollTo(top int) {
	list := p.listHandle()
	if top <= 0 || list == 0 {
		return
	}
	var r win.RECT
	r.Left = win.LVIR_BOUNDS
	if win.SendMessage(list, win.LVM_GETITEMRECT, 0, uintptr(unsafe.Pointer(&r))) == 0 {
		return
	}
	current := int(win.SendMessage(list, win.LVM_GETTOPINDEX, 0, 0))
	win.SendMessage(list, win.LVM_SCROLL, 0, uintptr((top-current)*int(r.Bottom-r.Top)))
}

// listHandle is the widest list view inside walk's table; the other one
// holds frozen columns, which this table has none of.
func (p *transferPage) listHandle() win.HWND {
	var list win.HWND
	var widest int32 = -1
	for child := win.GetWindow(p.table.Handle(), win.GW_CHILD); child != 0; child = win.GetWindow(child, win.GW_HWNDNEXT) {
		var r win.RECT
		win.GetClientRect(child, &r)
		if r.Right > widest {
			list, widest = child, r.Right
		}
	}
	return list
}

// finishedRows lists the finished files that were not cleared.
func (p *transferPage) finishedRows(now time.Time) []transferRow {
	rows := recentTransferRows(p.views, now)
	return slices.DeleteFunc(rows, func(row transferRow) bool { return p.cleared[row.key.id] })
}

// clearFinished removes the finished and failed files from the list. The
// engine's history and the activity log keep them.
func (p *transferPage) clearFinished() {
	p.cleared = map[uint64]bool{}
	for _, view := range p.views {
		if !view.Finished.IsZero() {
			p.cleared[view.ID] = true
		}
	}
	p.render(time.Now(), p.rates)
}
