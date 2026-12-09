package desktop

import (
	"fmt"
	"strings"
	"time"

	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"
	"github.com/lxn/win"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

// pairCards shows the folder pairs as a stack of cards, in the look of the
// Linux web page: name and tags, the two folders as chips, muted status
// lines, and the pair's actions on the right. Cards are rebuilt only when the
// set of pairs changes; otherwise a card repaints only when its content does.
type pairCards struct {
	owner   *desktop
	scroll  *walk.ScrollView
	empty   *walk.Label
	cards   []*pairCard
	current int
	fonts   cardFonts
}

type cardFonts struct{ name, body, strong, caption, mono *walk.Font }

type pairCard struct {
	id                     string
	frame, body            *walk.Composite
	face                   *walk.CustomWidget
	sync, edit, more, drop *walk.PushButton
	open, enable, include  *walk.Action
	review, clearNotice    *walk.Action
	retry                  *walk.Action
	shown                  pairCardView
	selected               bool
	colored                bool
	surface, border        walk.Color     // last card colors
	localChip              walk.Rectangle // last painted, in face pixels
}

// pairCardView is everything a card displays, so a refresh can skip cards
// whose content did not change.
type pairCardView struct {
	name, local, remote, arrow string
	tags                       [6]string
	state, summary, detail     string
	stateInk                   walk.Color
	tip                        string
	disabled                   bool
	canSync, canReview         bool
	notice, paused             bool
	retrying                   bool // waiting for the server to come back
}

const (
	cardButtons    = 4   // Sync now, Edit, More…, Remove
	cardFaceHeight = 100 // four text lines at 96 DPI
)

func (c *pairCards) widgets() []ui.Widget {
	return []ui.Widget{
		ui.Label{AssignTo: &c.empty, NoPrefix: true, TextColor: mutedText, Visible: false},
		ui.ScrollView{
			AssignTo: &c.scroll, StretchFactor: 10, // both axes, or walk will not stretch it horizontally
			Background: ui.SolidColorBrush{Color: base100},
			Layout:     ui.VBox{MarginsZero: true, Spacing: 10},
		},
	}
}

func (c *pairCards) attach() {
	c.current = -1
	c.fonts.name, _ = walk.NewFont("Segoe UI Semibold", 10, 0)
	c.fonts.body, _ = walk.NewFont("Segoe UI", 9, 0)
	c.fonts.strong, _ = walk.NewFont("Segoe UI Semibold", 9, 0)
	c.fonts.caption, _ = walk.NewFont("Segoe UI", 8, 0)
	c.fonts.mono, _ = walk.NewFont("Consolas", 9, 0)
	c.scroll.Disposing().Attach(func() {
		for _, font := range []*walk.Font{c.fonts.name, c.fonts.body, c.fonts.strong, c.fonts.caption, c.fonts.mono} {
			if font != nil {
				font.Dispose()
			}
		}
	})
}

// update shows views, one per pair in order, and keeps the selection on the
// same pair where it still exists.
func (c *pairCards) update(views []pairCardView, ids []string, emptyText string) {
	selected := ""
	if c.current >= 0 && c.current < len(c.cards) {
		selected = c.cards[c.current].id
	}
	if !c.sameIDs(ids) {
		c.rebuild(ids)
	}
	c.current = -1
	for i, id := range ids {
		if id == selected {
			c.current = i
		}
	}
	if c.current < 0 && len(ids) > 0 {
		c.current = 0
	}
	for i, card := range c.cards {
		card.show(views[i], i == c.current, c)
	}
	c.empty.SetVisible(len(ids) == 0)
	if c.empty.Text() != emptyText {
		c.empty.SetText(emptyText)
	}
}

func (c *pairCards) sameIDs(ids []string) bool {
	if len(ids) != len(c.cards) {
		return false
	}
	for i, card := range c.cards {
		if card.id != ids[i] {
			return false
		}
	}
	return true
}

func (c *pairCards) rebuild(ids []string) {
	c.scroll.SetSuspended(true)
	defer c.scroll.SetSuspended(false)
	for _, card := range c.cards {
		card.frame.Dispose()
	}
	c.cards = c.cards[:0]
	builder := ui.NewBuilder(c.scroll)
	for _, id := range ids {
		card := &pairCard{id: id}
		if err := card.widget(c).Create(builder); err != nil {
			c.owner.app.Log("", "warn", "could not show a folder pair: "+err.Error())
			continue
		}
		card.attach(c)
		c.cards = append(c.cards, card)
	}
	padButtons(c.scroll)
}

func (c *pairCards) index(id string) int {
	for i, card := range c.cards {
		if card.id == id {
			return i
		}
	}
	return -1
}

// selectCard makes card i current and repaints the old and new card.
func (c *pairCards) selectCard(i int) {
	if i < 0 || i >= len(c.cards) || i == c.current {
		return
	}
	c.current = i
	for j, card := range c.cards {
		card.show(card.shown, j == i, c)
	}
}

// step moves the selection by delta and focuses that card's first button.
func (c *pairCards) step(delta int) {
	next := c.current + delta
	if next < 0 || next >= len(c.cards) {
		return
	}
	c.selectCard(next)
	card := c.cards[next]
	if card.sync.Enabled() {
		card.sync.SetFocus()
	} else {
		card.edit.SetFocus()
	}
}

func (card *pairCard) widget(c *pairCards) ui.Composite {
	return ui.Composite{
		AssignTo: &card.frame, Background: ui.SolidColorBrush{Color: base300},
		MaxSize: ui.Size{Height: cardFaceHeight + 26}, // face, padding and border
		Layout:  ui.VBox{Margins: ui.Margins{Left: 1, Top: 1, Right: 1, Bottom: 1}},
		Children: []ui.Widget{ui.Composite{
			AssignTo: &card.body, Background: ui.SolidColorBrush{Color: base100},
			Layout: ui.HBox{Margins: ui.Margins{Left: 16, Top: 12, Right: 16, Bottom: 12}, Spacing: 16},
			Children: []ui.Widget{
				ui.CustomWidget{AssignTo: &card.face, PaintPixels: func(canvas *walk.Canvas, _ walk.Rectangle) error {
					card.paint(canvas, c)
					return nil
				}, PaintMode: ui.PaintBuffered, InvalidatesOnResize: true, StretchFactor: 10,
					MinSize: ui.Size{Height: cardFaceHeight}, MaxSize: ui.Size{Height: cardFaceHeight}},
				ui.Composite{Layout: ui.VBox{MarginsZero: true}, Children: []ui.Widget{
					ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 8}, Children: []ui.Widget{
						ui.PushButton{AssignTo: &card.sync, Text: "Sync now"},
						ui.PushButton{AssignTo: &card.edit, Text: "Edit…"},
						ui.PushButton{AssignTo: &card.more, Text: "More…", ToolTipText: "Open the folder, set the pair active or inactive, and other actions."},
						ui.PushButton{AssignTo: &card.drop, Text: "Remove…"},
					}},
					ui.VSpacer{},
				}},
			},
		}},
	}
}

// attach wires a new card's input. Every handler selects the card first,
// then runs the same action the window used before cards.
func (card *pairCard) attach(c *pairCards) {
	d := c.owner
	run := func(action func()) func() {
		return func() {
			if i := c.index(card.id); i >= 0 {
				c.selectCard(i)
				action()
			}
		}
	}
	card.sync.Clicked().Attach(run(func() { d.syncSelected(false) }))
	card.edit.Clicked().Attach(run(d.editSelected))
	card.drop.Clicked().Attach(run(d.removeSelected))
	if menu, err := walk.NewMenu(); err == nil {
		action := func(target **walk.Action, text string, handler func()) {
			*target = walk.NewAction()
			(*target).SetText(text)
			(*target).Triggered().Attach(run(handler))
			menu.Actions().Add(*target)
		}
		action(&card.open, "Open local folder", func() {
			if pair, ok := d.selected(); ok {
				d.openLocalFolder(pair.Local)
			}
		})
		menu.Actions().Add(walk.NewSeparatorAction())
		action(&card.enable, "Set inactive", d.toggleDisabled)
		action(&card.include, "Skip in Sync all", d.toggleIncluded)
		action(&card.review, "Review deletes…", func() { d.syncSelected(true) })
		action(&card.clearNotice, "Clear change notice", d.clearChangeNotice)
		action(&card.retry, "Retry now", d.retrySelected)
		card.more.SetContextMenu(menu)
		card.more.Clicked().Attach(run(card.popupMore))
	}
	hand := win.LoadCursor(0, win.MAKEINTRESOURCE(win.IDC_HAND))
	card.face.MouseMove().Attach(func(x, y int, _ walk.MouseButton) {
		if card.onLocalChip(x, y) {
			win.SetCursor(hand)
		}
	})
	card.face.MouseDown().Attach(func(x, y int, button walk.MouseButton) {
		i := c.index(card.id)
		if i < 0 {
			return
		}
		c.selectCard(i)
		if button == walk.LeftButton && card.onLocalChip(x, y) {
			d.openLocalFolder(card.shown.local)
		}
	})
	card.body.MouseDown().Attach(func(x, y int, button walk.MouseButton) {
		if i := c.index(card.id); i >= 0 {
			c.selectCard(i)
		}
	})
	for _, button := range []*walk.PushButton{card.sync, card.edit, card.more, card.drop} {
		keys := button.ShortcutActions()
		key := func(k walk.Key, handler func()) {
			action := walk.NewAction()
			action.SetShortcut(walk.Shortcut{Key: k})
			action.Triggered().Attach(handler)
			keys.Add(action)
		}
		key(walk.KeyDown, func() { c.step(1) })
		key(walk.KeyUp, func() { c.step(-1) })
		key(walk.KeyDelete, run(d.removeSelected))
	}
}

func (card *pairCard) onLocalChip(x, y int) bool {
	r := card.localChip
	return r.Width > 0 && x >= r.X && x < r.X+r.Width && y >= r.Y && y < r.Y+r.Height
}

// popupMore opens the More menu under its button.
func (card *pairCard) popupMore() {
	point := win.POINT{Y: int32(card.more.HeightPixels())}
	win.ClientToScreen(card.more.Handle(), &point)
	card.more.SendMessage(win.WM_CONTEXTMENU, uintptr(card.more.Handle()), uintptr(win.MAKELONG(uint16(point.X), uint16(point.Y))))
}

// show updates the card when its content or selection changed.
func (card *pairCard) show(v pairCardView, selected bool, c *pairCards) {
	if v == card.shown && selected == card.selected && card.shown.name != "" {
		return
	}
	tipChanged := v.tip != card.shown.tip
	card.shown, card.selected = v, selected
	surface, border := base100, base300
	switch {
	case v.disabled && selected:
		surface, border = inactiveTint, cardLine
	case v.disabled:
		surface, border = inactiveTint, inactiveLine
	case selected:
		surface, border = cardSelected, cardLine
	}
	// walk disposes a brush once no window uses it, so each change gets its own.
	if !card.colored || card.border != border {
		if brush, err := walk.NewSolidColorBrush(border); err == nil {
			card.frame.SetBackground(brush)
			win.RedrawWindow(card.frame.Handle(), nil, 0, win.RDW_INVALIDATE|win.RDW_ERASE)
		}
	}
	if !card.colored || card.surface != surface {
		if brush, err := walk.NewSolidColorBrush(surface); err == nil {
			card.body.SetBackground(brush)
			win.RedrawWindow(card.body.Handle(), nil, 0, win.RDW_INVALIDATE|win.RDW_ERASE|win.RDW_ALLCHILDREN)
		}
	}
	card.colored, card.surface, card.border = true, surface, border
	card.face.Invalidate()
	if tipChanged {
		card.face.SetToolTipText(v.tip)
	}
	card.sync.SetEnabled(v.canSync)
	tip := ""
	if v.disabled {
		tip = enableToSyncTip
	}
	if card.sync.ToolTipText() != tip {
		card.sync.SetToolTipText(tip)
	}
	if card.enable == nil {
		return
	}
	enableText, enableTip := "Set inactive", disableTip
	if v.disabled {
		enableText, enableTip = "Set active", "Let this pair sync and watch its folder again."
	}
	card.enable.SetText(enableText)
	card.enable.SetToolTip(enableTip)
	includeText, includeTip := "Skip in Sync all", skipInSyncAllTip
	if v.paused {
		includeText, includeTip = "Include in Sync all", "Include this pair the next time you click Sync all."
	}
	card.include.SetText(includeText)
	card.include.SetToolTip(includeTip)
	card.review.SetVisible(v.canReview)
	card.review.SetToolTip("Review why the deletion safety check stopped this pair. If you approve, FolderSync retries the sync and moves affected files to trash.")
	card.clearNotice.SetEnabled(v.notice)
	card.clearNotice.SetToolTip("Dismiss the local changes notice for this pair. Sync history and files stay as they are.")
	card.retry.SetVisible(v.retrying)
	card.retry.SetToolTip("Check the server again now instead of waiting for the next retry.")
}

// paint draws the card's four text lines: name and tags, the folder chips,
// the colored state with the last run, and the monitor and check interval.
func (card *pairCard) paint(canvas *walk.Canvas, c *pairCards) {
	v, f := card.shown, c.fonts
	size := card.face.BoundsPixels()
	bounds := walk.Rectangle{Width: size.Width, Height: size.Height}
	dpi := canvas.DPI()
	px := func(n int) int { return scalePixels(n, dpi) }
	background, ink, chipInk, arrowInk := base100, contentInk, contentInk, primaryInk
	if card.selected {
		background = cardSelected
	}
	if v.disabled {
		background, ink, chipInk, arrowInk = inactiveTint, mutedText, mutedText, mutedText
	}
	fillRect(canvas, bounds, background)
	measure := func(text string, font *walk.Font) int { return textWidth(canvas, text, font) }
	flags := walk.TextSingleLine | walk.TextNoPrefix | walk.TextVCenter
	right := bounds.Width
	// Line 1: name, then outlined tags while they fit.
	y, h := 0, px(22)
	nameWidth := min(measure(v.name, f.name), right/2)
	canvas.DrawTextPixels(v.name, f.name, ink, walk.Rectangle{X: 0, Y: y, Width: nameWidth, Height: h}, flags|walk.TextEndEllipsis)
	x := nameWidth + px(10)
	for _, tag := range v.tags {
		if tag == "" {
			continue
		}
		w := measure(tag, f.caption) + px(12)
		if x+w > right {
			break
		}
		chip := walk.Rectangle{X: x, Y: y + px(3), Width: w, Height: h - px(6)}
		tagLine, tagInk := base300, mutedText
		if v.disabled && tag == v.tags[5] {
			tagLine, tagInk = inactiveLine, inactiveInk
		}
		outline(canvas, chip, tagLine)
		canvas.DrawTextPixels(tag, f.caption, tagInk, walk.Rectangle{X: chip.X, Y: chip.Y, Width: chip.Width, Height: chip.Height}, flags|walk.TextCenter)
		x += w + px(6)
	}
	// Line 2: local chip, arrow, remote chip; each chip shrinks with a path ellipsis.
	y, h = px(28), px(24)
	arrowWidth := measure(v.arrow, f.name) + px(12)
	pad := px(8)
	localWidth, remoteWidth := measure(v.local, f.mono)+2*pad, measure(v.remote, f.mono)+2*pad
	room := right - arrowWidth
	if localWidth+remoteWidth > room {
		half := room / 2
		switch {
		case localWidth <= half:
			remoteWidth = room - localWidth
		case remoteWidth <= half:
			localWidth = room - remoteWidth
		default:
			localWidth, remoteWidth = half, room-half
		}
	}
	chip := func(x, w int, text string) walk.Rectangle {
		r := walk.Rectangle{X: x, Y: y, Width: max(w, 0), Height: h}
		fillRect(canvas, r, base200)
		canvas.DrawTextPixels(text, f.mono, chipInk, walk.Rectangle{X: r.X + pad, Y: r.Y, Width: r.Width - 2*pad, Height: r.Height}, flags|walk.TextPathEllipsis)
		return r
	}
	card.localChip = chip(0, localWidth, v.local)
	canvas.DrawTextPixels(v.arrow, f.name, arrowInk, walk.Rectangle{X: localWidth, Y: y, Width: arrowWidth, Height: h}, flags|walk.TextCenter)
	chip(localWidth+arrowWidth, remoteWidth, fitServerPath(v.remote, remoteWidth-2*pad, func(s string) int { return measure(s, f.mono) }))
	// Line 3: state in its color, then the last run in muted text.
	y, h = px(58), px(20)
	stateWidth := measure(v.state, f.strong)
	canvas.DrawTextPixels(v.state, f.strong, v.stateInk, walk.Rectangle{X: 0, Y: y, Width: stateWidth, Height: h}, flags)
	if v.summary != "" {
		x := stateWidth + px(8)
		canvas.DrawTextPixels(v.summary, f.body, mutedText, walk.Rectangle{X: x, Y: y, Width: right - x, Height: h}, flags|walk.TextEndEllipsis)
	}
	// Line 4: monitor and automatic sync.
	y = px(80)
	canvas.DrawTextPixels(v.detail, f.body, mutedText, walk.Rectangle{X: 0, Y: y, Width: right, Height: h}, flags|walk.TextEndEllipsis)
}

func textWidth(canvas *walk.Canvas, text string, font *walk.Font) int {
	r, _, _ := canvas.MeasureTextPixels(text, font, walk.Rectangle{Width: 1 << 15, Height: 1 << 10}, walk.TextCalcRect|walk.TextSingleLine|walk.TextNoPrefix)
	return r.Width
}

// faceWidth is the face width that shows every line of v in full; paint
// uses the same measures.
func faceWidth(v pairCardView, f cardFonts, measure func(string, *walk.Font) int, px func(int) int) int {
	name := measure(v.name, f.name)
	line1 := name + px(10)
	for _, tag := range v.tags {
		if tag != "" {
			line1 += measure(tag, f.caption) + px(12) + px(6)
		}
	}
	line1 = max(line1, 2*name) // the name gets at most half
	line2 := measure(v.local, f.mono) + measure(v.remote, f.mono) + 4*px(8) + measure(v.arrow, f.name) + px(12)
	line3 := measure(v.state, f.strong)
	if v.summary != "" {
		line3 += px(8) + measure(v.summary, f.body)
	}
	return max(line1, line2, line3, measure(v.detail, f.body))
}

// neededFaceWidth is the widest card face in pixels, or 0 without cards.
func (c *pairCards) neededFaceWidth() int {
	if len(c.cards) == 0 {
		return 0
	}
	canvas, err := c.cards[0].face.CreateCanvas()
	if err != nil {
		return 0
	}
	defer canvas.Dispose()
	dpi := canvas.DPI()
	measure := func(text string, font *walk.Font) int { return textWidth(canvas, text, font) }
	px := func(n int) int { return scalePixels(n, dpi) }
	widest := 0
	for _, card := range c.cards {
		widest = max(widest, faceWidth(card.shown, c.fonts, measure, px))
	}
	return widest
}

// outline draws a 1-pixel rectangle border.
func outline(canvas *walk.Canvas, r walk.Rectangle, color walk.Color) {
	fillRect(canvas, walk.Rectangle{X: r.X, Y: r.Y, Width: r.Width, Height: 1}, color)
	fillRect(canvas, walk.Rectangle{X: r.X, Y: r.Y + r.Height - 1, Width: r.Width, Height: 1}, color)
	fillRect(canvas, walk.Rectangle{X: r.X, Y: r.Y, Width: 1, Height: r.Height}, color)
	fillRect(canvas, walk.Rectangle{X: r.X + r.Width - 1, Y: r.Y, Width: 1, Height: r.Height}, color)
}

// cardView builds what a pair's card shows from the same data the table used.
func cardView(pair core.PairView, row pairRow, watch *directoryWatch, connection string, appPaused bool) pairCardView {
	st := pair.Status
	v := pairCardView{name: pair.Name, local: pair.Local, remote: pair.Remote, disabled: pair.Disabled, paused: pair.Paused}
	if connection != "" {
		v.remote = connection + "  " + pair.Remote
	}
	v.arrow = map[string]string{config.DirTwoWay: "⇄", config.DirUpload: "→", config.DirDownload: "←"}[pair.Direction]
	v.tags[0] = directionName(pair.Direction)
	if pair.Direction == config.DirTwoWay {
		if i := indexOf(conflictModes, pair.Conflict); i >= 0 {
			v.tags[1] = strings.ToLower(conflictLabels[i][:1]) + conflictLabels[i][1:]
		}
	} else if i := indexOf(oneWayModes, pair.OneWayMode); i >= 0 {
		v.tags[1] = strings.ToLower(oneWayLabels[i][:1]) + oneWayLabels[i][1:]
	}
	if pair.FollowLinks {
		v.tags[2] = "follows links"
	}
	if pair.AutoSync {
		v.tags[3] = "auto sync"
	}
	if pair.Paused {
		v.tags[4] = "skipped in Sync all"
	}
	if pair.Disabled {
		v.tags[5] = "Inactive"
	}
	v.state = row.cells[pairStatusColumn]
	v.stateInk = contentInk
	if ink, ok := pairStatusColor(v.state); ok {
		v.stateInk = ink
	}
	switch {
	case pair.Disabled:
		v.summary = "This pair does not sync until you set it to Active."
	case !st.RetryAt.IsZero() && !st.Running && !st.Queued:
		v.summary = retryText(st, time.Now()) + ". " + errorText(st)
	case st.LastError != "" && !st.Running && !st.Queued:
		v.summary = errorText(st)
	case !st.LastEnd.IsZero() && !st.Running && !st.Queued:
		sum := st.Summary
		v.summary = fmt.Sprintf("%s: %d up, %d down, %d moved to trash, %d conflicts, %d warnings.",
			st.LastEnd.Local().Format(core.DayClockLayout), sum.Uploaded, sum.Downloaded,
			sum.DeletedLocal+sum.DeletedRemote, sum.Conflicts, sum.Warnings)
		if sum.DeletesDeferred {
			v.summary += " Deletions are waiting for a manual sync."
		}
	}
	monitor := "Local folder monitor: " + strings.ToLower(row.cells[5]) + "."
	if watch == nil && !pair.MonitorLocal {
		monitor = "Local folder monitor off."
	}
	automatic := " Automatic sync off."
	if pair.AutoSync {
		automatic = fmt.Sprintf(" Automatic sync on, checks the server every %d s.", config.ClampCheckSeconds(pair.CheckSeconds))
	}
	v.detail = monitor + automatic
	if watch != nil {
		if failure := watch.failure.Load(); failure != nil {
			v.detail += " Folder monitor: " + *failure
		}
	}
	idle := !st.Queued && !st.Running && !appPaused
	v.canSync = idle && !pair.Disabled
	v.canReview = v.canSync && st.NeedsConfirm
	v.retrying = !st.RetryAt.IsZero() && !pair.Disabled && !appPaused
	v.notice = watch != nil && watch.changed.Load()
	v.tip = pairDetail(pair)
	if connection != "" {
		v.tip += "\r\nConnection: " + connection
	}
	return v
}

func indexOf(list []string, value string) int {
	for i, item := range list {
		if item == value {
			return i
		}
	}
	return -1
}

// fitServerPath shortens a server path in the middle so it fits width.
// Windows' path ellipsis only splits at backslashes, so a server path was
// cut off at the end instead.
func fitServerPath(text string, width int, measure func(string) int) string {
	if measure(text) <= width {
		return text
	}
	parts := strings.Split(text, "/")
	for i := 2; i < len(parts); i++ {
		short := parts[0] + "/…/" + strings.Join(parts[i:], "/")
		if measure(short) <= width {
			return short
		}
	}
	return text
}
