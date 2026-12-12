package desktop

import (
	"context"
	"fmt"
	"sync"
	"time"
	"unsafe"

	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

// The folder tree of the pair editor: the subfolders of the source side,
// loaded one level at a time, each with a three-state box. Unticking a
// folder adds it to the pair's excluded folders.

// Geometry at 96 DPI.
const (
	treeHeaderHeight = 26
	treeRowHeight    = 22
	treeIndent       = 18
	treeBox          = 13
)

// Colors of the tree that the general palette does not have.
var (
	treeBlue      = walk.RGB(0x3B, 0x5B, 0x8C)
	excludedTint  = walk.RGB(0xF8, 0xEE, 0xF0)
	excludedInk   = walk.RGB(0xA3, 0x3F, 0x55)
	disabledFill  = walk.RGB(0xE9, 0xEC, 0xF0)
	boxBorder     = walk.RGB(0x8A, 0x94, 0xA3)
	disabledLines = walk.RGB(0xC3, 0xC9, 0xD2)
)

type treeNode struct {
	row      core.Subfolder
	depth    int
	open     bool
	loaded   bool
	loading  bool
	children []*treeNode
	size     int64
	sized    bool
	capped   bool   // the count stopped early; size is a lower bound
	failed   string // the folder could not be listed
}

type folderTree struct {
	control *walk.CustomWidget
	roots   []*treeNode
	rows    []*treeNode // the rows shown, in order
	top     int         // first row in view
	focus   int
	exclude []string
	// source lists one level; pair is the pair as edited now.
	source  func(ctx context.Context, pair config.Pair, rel string) ([]core.Subfolder, error)
	pair    func() config.Pair
	sizes   bool // count sizes (local source only)
	enabled bool // false while Include subfolders is off
	root    string
	status  string // shown when there are no rows
	changed func()
	fonts   struct{ body, strike, small, strong *walk.Font }
	ctx     context.Context
	cancel  context.CancelFunc
	gen     int // bumped on every reload, so late results are dropped
	mu      sync.Mutex
	// Size counting, guarded by mu.
	jobs     []sizeJob
	counting bool
	stopWalk context.CancelFunc
}

func (t *folderTree) widget() ui.CustomWidget {
	return ui.CustomWidget{
		AssignTo: &t.control, PaintPixels: releasingMeasure(t.paint), PaintMode: ui.PaintBuffered, InvalidatesOnResize: true,
		Style: win.WS_TABSTOP | win.WS_VSCROLL, MinSize: ui.Size{Height: 160}, StretchFactor: 10,
	}
}

// attach wires input once the control exists.
func (t *folderTree) attach() {
	t.fonts.body, _ = walk.NewFont(uiFamily, 9, 0)
	t.fonts.strike, _ = walk.NewFont(uiFamily, 9, walk.FontStrikeOut)
	t.fonts.small, _ = walk.NewFont(uiFamily, 8, 0)
	t.fonts.strong, _ = walk.NewFont(uiSemibold, 9, strongStyle())
	t.enabled = true
	t.ctx, t.cancel = context.WithCancel(context.Background())
	t.control.Disposing().Attach(func() { t.cancel() })
	t.control.MouseDown().Attach(t.mouseDown)
	t.control.KeyDown().Attach(t.keyDown)
	t.control.SizeChanged().Attach(t.updateScroll)
	t.control.FocusedChanged().Attach(func() { t.control.Invalidate() })
	t.control.Accessibility().SetRole(walk.AccRoleOutline)
	t.subclass()
}

// subclass takes the arrow keys inside the dialog and handles the scroll bar
// and the mouse wheel.
func (t *folderTree) subclass() {
	hwnd := t.control.Handle()
	var previous uintptr
	proc := windows.NewCallback(func(h win.HWND, msg uint32, wParam, lParam uintptr) uintptr {
		switch msg {
		case win.WM_GETDLGCODE:
			return win.DLGC_WANTARROWS | win.DLGC_WANTCHARS
		case win.WM_VSCROLL:
			t.scrollBar(int(win.LOWORD(uint32(wParam))))
			return 0
		case win.WM_MOUSEWHEEL:
			delta := int(int16(win.HIWORD(uint32(wParam))))
			t.scrollTo(t.top - delta/40)
			return 0
		}
		return win.CallWindowProc(previous, h, msg, wParam, lParam)
	})
	previous = win.SetWindowLongPtr(hwnd, win.GWLP_WNDPROC, proc)
}

// load reads the top level again, for a new folder or direction.
func (t *folderTree) load(root string) {
	t.mu.Lock()
	t.gen++
	gen := t.gen
	t.jobs = nil
	if t.stopWalk != nil {
		t.stopWalk()
	}
	t.mu.Unlock()
	t.root, t.roots, t.rows, t.top, t.focus = root, nil, nil, 0, 0
	t.status = "Loading folders…"
	if root == "" {
		t.status = "Choose the folder first."
		t.refresh()
		return
	}
	t.refresh()
	pair := t.pair() // read the controls here, on the UI thread
	go func() {
		rows, err := t.source(t.ctx, pair, "")
		t.control.Synchronize(func() {
			if t.control.IsDisposed() || !t.current(gen) {
				return
			}
			if err != nil {
				t.status = "Could not read the folder: " + err.Error()
			} else {
				t.roots = t.nodes(rows, 0)
				t.status = "This folder has no subfolders."
				t.countSizes(gen, t.roots)
			}
			t.refresh()
		})
	}()
}

func (t *folderTree) current(gen int) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return gen == t.gen
}

func (t *folderTree) nodes(rows []core.Subfolder, depth int) []*treeNode {
	out := make([]*treeNode, len(rows))
	for i, row := range rows {
		out[i] = &treeNode{row: row, depth: depth}
	}
	return out
}

// A folder's count stops at these, and its size shows as "over" the count
// so far, so a big drive or a slow share can't keep the disk busy for long.
const (
	sizeCountFiles = 200_000
	sizeCountTime  = 10 * time.Second
)

type sizeJob struct {
	gen   int
	pair  config.Pair
	nodes []*treeNode
}

// countSizes queues the folders for counting. One walk runs at a time,
// across the whole tree; a reload stops the walk that is running.
func (t *folderTree) countSizes(gen int, nodes []*treeNode) {
	if !t.sizes || len(nodes) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.jobs = append(t.jobs, sizeJob{gen: gen, pair: t.pair(), nodes: nodes})
	if !t.counting {
		t.counting = true
		go t.countWorker()
	}
}

func (t *folderTree) countWorker() {
	for {
		t.mu.Lock()
		if len(t.jobs) == 0 || t.ctx.Err() != nil {
			t.counting, t.jobs = false, nil
			t.mu.Unlock()
			return
		}
		job := t.jobs[0]
		t.jobs = t.jobs[1:]
		t.mu.Unlock()
		for _, node := range job.nodes {
			if !t.current(job.gen) {
				break
			}
			t.countOne(job, node)
		}
	}
}

func (t *folderTree) countOne(job sizeJob, node *treeNode) {
	ctx, stop := context.WithTimeout(t.ctx, sizeCountTime)
	defer stop()
	t.mu.Lock()
	t.stopWalk = stop
	stale := t.gen != job.gen
	t.mu.Unlock()
	if stale {
		return
	}
	size, _, err := core.FolderSize(ctx, job.pair, node.row.Rel, func(_ int64, files int) {
		if files >= sizeCountFiles {
			stop()
		}
	})
	t.mu.Lock()
	t.stopWalk = nil
	t.mu.Unlock()
	if t.ctx.Err() != nil || !t.current(job.gen) {
		return
	}
	capped := err != nil && ctx.Err() != nil
	t.control.Synchronize(func() {
		if t.control.IsDisposed() || !t.current(job.gen) {
			return
		}
		node.size, node.sized, node.capped = size, true, capped
		t.control.Invalidate()
		if t.changed != nil {
			t.changed()
		}
	})
}

// toggleOpen expands or folds a row, loading its subfolders the first time.
func (t *folderTree) toggleOpen(node *treeNode) {
	if node.loaded && len(node.children) == 0 || node.row.State == core.FolderAlwaysSkipped {
		return
	}
	node.open = !node.open
	if node.open && !node.loaded && !node.loading {
		node.loading = true
		t.mu.Lock()
		gen := t.gen
		t.mu.Unlock()
		pair := t.pair()
		go func() {
			rows, err := t.source(t.ctx, pair, node.row.Rel)
			t.control.Synchronize(func() {
				if t.control.IsDisposed() || !t.current(gen) {
					return
				}
				node.loading, node.loaded = false, true
				if err != nil {
					node.failed = err.Error()
				} else {
					node.children = t.nodes(rows, node.depth+1)
					t.restate()
					t.countSizes(gen, node.children)
				}
				t.refresh()
			})
		}()
	}
	t.refresh()
}

// tickable reports whether the row's box can change.
func (t *folderTree) tickable(node *treeNode) bool {
	switch {
	case !t.enabled || node.row.Inherited:
		return false
	case node.row.State == core.FolderByPattern || node.row.State == core.FolderAlwaysSkipped:
		return false
	}
	return true
}

// toggleTick unticks an included or partly synced folder, or ticks an
// excluded one.
func (t *folderTree) toggleTick(node *treeNode) {
	if !t.tickable(node) {
		return
	}
	var list []string
	var err error
	if node.row.State == core.FolderExcluded {
		list, err = config.IncludeFolder(t.exclude, node.row.Rel)
	} else {
		list, err = config.ExcludeFolder(t.exclude, node.row.Rel)
	}
	if err != nil {
		return
	}
	t.exclude = list
	t.restate()
	t.refresh()
	if t.changed != nil {
		t.changed()
	}
}

// restate works out every loaded row's state again from the pair as edited
// now, after a tick or a change of patterns.
func (t *folderTree) restate() {
	var all []*treeNode
	var walkNodes func([]*treeNode)
	walkNodes = func(nodes []*treeNode) {
		for _, n := range nodes {
			all = append(all, n)
			walkNodes(n.children)
		}
	}
	walkNodes(t.roots)
	rows := make([]core.Subfolder, len(all))
	for i, n := range all {
		rows[i] = n.row
	}
	pair := t.pair()
	pair.ExcludeFolders = t.exclude
	states, err := core.RowStates(pair, rows)
	if err != nil {
		return // a bad pattern; the Filters tab shows it
	}
	for i, n := range all {
		n.row = states[i]
	}
}

// refresh rebuilds the visible rows and repaints.
func (t *folderTree) refresh() {
	t.rows = t.rows[:0]
	var add func([]*treeNode)
	add = func(nodes []*treeNode) {
		for _, n := range nodes {
			t.rows = append(t.rows, n)
			if n.open {
				add(n.children)
			}
		}
	}
	add(t.roots)
	t.focus = min(max(0, t.focus), max(0, len(t.rows)-1))
	t.updateScroll()
	t.control.Invalidate()
}

func (t *folderTree) setEnabled(enabled bool) {
	if t.enabled != enabled {
		t.enabled = enabled
		t.control.Invalidate()
	}
}

// pageRows is how many rows fit below the header.
func (t *folderTree) pageRows() int {
	dpi := t.control.DPI()
	h := t.control.ClientBoundsPixels().Height - scalePixels(treeHeaderHeight, dpi)
	return max(1, h/scalePixels(treeRowHeight, dpi))
}

func (t *folderTree) scrollTo(top int) {
	top = min(max(0, top), max(0, len(t.rows)-t.pageRows()))
	if top != t.top {
		t.top = top
		t.updateScroll()
		t.control.Invalidate()
	}
}

func (t *folderTree) scrollBar(code int) {
	switch code {
	case win.SB_LINEUP:
		t.scrollTo(t.top - 1)
	case win.SB_LINEDOWN:
		t.scrollTo(t.top + 1)
	case win.SB_PAGEUP:
		t.scrollTo(t.top - t.pageRows())
	case win.SB_PAGEDOWN:
		t.scrollTo(t.top + t.pageRows())
	case win.SB_THUMBTRACK, win.SB_THUMBPOSITION:
		info := win.SCROLLINFO{FMask: win.SIF_TRACKPOS}
		info.CbSize = uint32(unsafeSizeofScrollInfo)
		win.GetScrollInfo(t.control.Handle(), win.SB_VERT, &info)
		t.scrollTo(int(info.NTrackPos))
	}
}

func (t *folderTree) updateScroll() {
	if t.control == nil {
		return
	}
	t.top = min(t.top, max(0, len(t.rows)-t.pageRows()))
	info := win.SCROLLINFO{FMask: win.SIF_RANGE | win.SIF_PAGE | win.SIF_POS, NMin: 0,
		NMax: int32(max(0, len(t.rows)-1)), NPage: uint32(t.pageRows()), NPos: int32(t.top)}
	info.CbSize = uint32(unsafeSizeofScrollInfo)
	win.SetScrollInfo(t.control.Handle(), win.SB_VERT, &info, true)
}

// layout of one row, in pixels.
type treeRow struct {
	rect, expander, box walk.Rectangle
	textX               int
}

func (t *folderTree) rowAt(i int) treeRow {
	dpi := t.control.DPI()
	width := t.control.ClientBoundsPixels().Width
	y := scalePixels(treeHeaderHeight, dpi) + (i-t.top)*scalePixels(treeRowHeight, dpi)
	h := scalePixels(treeRowHeight, dpi)
	x := scalePixels(8+t.rows[i].depth*treeIndent, dpi)
	box := scalePixels(treeBox, dpi)
	r := treeRow{rect: walk.Rectangle{X: 0, Y: y, Width: width, Height: h}}
	r.expander = walk.Rectangle{X: x, Y: y, Width: scalePixels(14, dpi), Height: h}
	r.box = walk.Rectangle{X: x + scalePixels(16, dpi), Y: y + (h-box)/2, Width: box, Height: box}
	r.textX = r.box.X + box + scalePixels(6, dpi)
	return r
}

func (t *folderTree) indexAt(y int) int {
	dpi := t.control.DPI()
	y -= scalePixels(treeHeaderHeight, dpi)
	if y < 0 {
		return -1
	}
	i := t.top + y/scalePixels(treeRowHeight, dpi)
	if i >= len(t.rows) {
		return -1
	}
	return i
}

func (t *folderTree) mouseDown(x, y int, button walk.MouseButton) {
	t.control.SetFocus()
	i := t.indexAt(y)
	if button != walk.LeftButton || i < 0 {
		return
	}
	t.focus = i
	r, node := t.rowAt(i), t.rows[i]
	switch {
	case x >= r.expander.X && x < r.expander.X+r.expander.Width:
		t.toggleOpen(node)
	case x >= r.box.X-2 && x < r.box.X+r.box.Width+2:
		t.toggleTick(node)
	}
	t.control.Invalidate()
}

func (t *folderTree) keyDown(key walk.Key) {
	if len(t.rows) == 0 {
		return
	}
	node := t.rows[t.focus]
	switch key {
	case walk.KeyUp:
		t.focus = max(0, t.focus-1)
	case walk.KeyDown:
		t.focus = min(len(t.rows)-1, t.focus+1)
	case walk.KeyRight:
		if !node.open {
			t.toggleOpen(node)
		}
	case walk.KeyLeft:
		if node.open {
			t.toggleOpen(node)
		}
	case walk.KeySpace:
		t.toggleTick(node)
	default:
		return
	}
	if t.focus < t.top {
		t.scrollTo(t.focus)
	} else if t.focus >= t.top+t.pageRows() {
		t.scrollTo(t.focus - t.pageRows() + 1)
	}
	t.control.Invalidate()
}

func (t *folderTree) paint(canvas *walk.Canvas, _ walk.Rectangle) error {
	bounds, dpi := t.control.ClientBoundsPixels(), canvas.DPI()
	fillRect(canvas, bounds, base100)
	header := walk.Rectangle{Width: bounds.Width, Height: scalePixels(treeHeaderHeight, dpi)}
	fillRect(canvas, header, base200)
	fillRect(canvas, walk.Rectangle{Y: header.Height - 1, Width: bounds.Width, Height: 1}, base300)
	pad := scalePixels(8, dpi)
	label := "Subfolders of " + t.root
	if t.root == "" {
		label = "Subfolders"
	}
	drawText(canvas, label, t.fonts.strong, contentInk, walk.Rectangle{X: pad, Width: bounds.Width - scalePixels(90, dpi), Height: header.Height}, walk.TextVCenter|walk.TextPathEllipsis)
	if t.sizes {
		drawText(canvas, "Size", t.fonts.strong, mutedText, walk.Rectangle{X: bounds.Width - scalePixels(90, dpi), Width: scalePixels(90, dpi) - pad, Height: header.Height}, walk.TextVCenter|walk.TextRight)
	}
	if len(t.rows) == 0 {
		drawText(canvas, t.status, t.fonts.body, mutedText, walk.Rectangle{X: pad, Y: header.Height + pad, Width: bounds.Width - 2*pad, Height: scalePixels(treeRowHeight, dpi)}, walk.TextVCenter)
		return nil
	}
	last := min(len(t.rows), t.top+t.pageRows()+1)
	for i := t.top; i < last; i++ {
		t.paintRow(canvas, i, dpi)
	}
	return nil
}

func (t *folderTree) paintRow(canvas *walk.Canvas, i, dpi int) {
	r, node := t.rowAt(i), t.rows[i]
	state := node.row.State
	excluded := state == core.FolderExcluded
	if excluded && t.enabled {
		fillRect(canvas, r.rect, excludedTint)
	}
	if i == t.focus && t.control.Focused() {
		fillRect(canvas, r.rect, selectedTint)
		paintFocusOutline(canvas, r.rect, dpi)
	}
	// Expander: an arrow until the folder is known to be empty.
	if state != core.FolderAlwaysSkipped && !(node.loaded && len(node.children) == 0) {
		glyph := "▸"
		if node.open {
			glyph = "▾"
		}
		drawText(canvas, glyph, t.fonts.body, mutedText, r.expander, walk.TextVCenter|walk.TextCenter)
	}
	t.paintBox(canvas, r.box, node, dpi)

	ink, font := contentInk, t.fonts.body
	tag, tagInk := "", mutedText
	switch {
	case !t.enabled:
		ink = mutedText
	case excluded:
		ink, font, tag, tagInk = excludedInk, t.fonts.strike, "excluded", excludedInk
	case state == core.FolderByPattern:
		ink, font, tag = mutedText, t.fonts.strike, "by pattern "+node.row.Pattern
	case state == core.FolderAlwaysSkipped:
		ink, tag = mutedText, "always skipped"
	}
	if node.row.Inherited {
		tag = ""
	}
	sizeWidth := scalePixels(90, dpi)
	textRight := r.rect.Width - sizeWidth
	name := node.row.Name
	nameWidth := min(textWidth(canvas, name, font), textRight-r.textX)
	drawText(canvas, name, font, ink, walk.Rectangle{X: r.textX, Y: r.rect.Y, Width: nameWidth + 2, Height: r.rect.Height}, walk.TextVCenter)
	x := r.textX + nameWidth + scalePixels(8, dpi)
	if tag != "" && x < textRight {
		t.paintTag(canvas, tag, tagInk, x, r.rect, textRight, dpi)
	}
	if node.loading {
		drawText(canvas, "loading…", t.fonts.small, mutedText, walk.Rectangle{X: x, Y: r.rect.Y, Width: textRight - x, Height: r.rect.Height}, walk.TextVCenter)
	} else if node.failed != "" {
		drawText(canvas, "could not read", t.fonts.small, errorInk, walk.Rectangle{X: x, Y: r.rect.Y, Width: textRight - x, Height: r.rect.Height}, walk.TextVCenter)
	}
	if t.sizes && state != core.FolderAlwaysSkipped {
		size := "counting…"
		if node.sized {
			size = core.FormatSize(node.size)
			if node.capped {
				size = "over " + size
			}
		}
		drawText(canvas, size, t.fonts.small, mutedText, walk.Rectangle{X: textRight, Y: r.rect.Y, Width: sizeWidth - scalePixels(8, dpi), Height: r.rect.Height}, walk.TextVCenter|walk.TextRight)
	}
}

// paintTag draws a small outlined label.
func (t *folderTree) paintTag(canvas *walk.Canvas, text string, ink walk.Color, x int, row walk.Rectangle, right, dpi int) {
	padX, h := scalePixels(5, dpi), scalePixels(16, dpi)
	w := min(textWidth(canvas, text, t.fonts.small)+2*padX, right-x)
	if w <= 2*padX {
		return
	}
	tag := walk.Rectangle{X: x, Y: row.Y + (row.Height-h)/2, Width: w, Height: h}
	strokeBox(canvas, tag, ink, dpi)
	drawText(canvas, text, t.fonts.small, ink, walk.Rectangle{X: x + padX, Y: tag.Y, Width: w - 2*padX, Height: h}, walk.TextVCenter)
}

// paintBox draws the three-state box: filled with a tick, a small square
// for partly synced, or empty.
func (t *folderTree) paintBox(canvas *walk.Canvas, box walk.Rectangle, node *treeNode, dpi int) {
	state := node.row.State
	if !t.tickable(node) {
		fillRect(canvas, box, disabledFill)
		strokeBox(canvas, box, disabledLines, dpi)
		if state == core.FolderPartial || state == core.FolderIncluded {
			inner := insetRect(box, scalePixels(3, dpi))
			fillRect(canvas, inner, disabledLines)
		}
		return
	}
	switch state {
	case core.FolderIncluded:
		fillRect(canvas, box, treeBlue)
		paintTick(canvas, box, dpi)
	case core.FolderPartial:
		fillRect(canvas, box, base100)
		strokeBox(canvas, box, treeBlue, dpi)
		fillRect(canvas, insetRect(box, scalePixels(3, dpi)), treeBlue)
	default:
		fillRect(canvas, box, base100)
		strokeBox(canvas, box, boxBorder, dpi)
	}
}

// paintTick draws a white tick from whole-pixel runs, crisp at any scale.
func paintTick(canvas *walk.Canvas, box walk.Rectangle, dpi int) {
	line := max(2, scalePixels(2, dpi))
	unit := float64(box.Width) / 13
	// Short stroke down to the corner, then the long stroke up.
	points := [][2]float64{{3, 6.5}, {5.5, 9}, {10, 4}}
	for s := 0; s < 2; s++ {
		x0, y0 := points[s][0]*unit, points[s][1]*unit
		x1, y1 := points[s+1][0]*unit, points[s+1][1]*unit
		steps := int(max(fabs(x1-x0), fabs(y1-y0))) + 1
		for k := 0; k <= steps; k++ {
			x := x0 + (x1-x0)*float64(k)/float64(steps)
			y := y0 + (y1-y0)*float64(k)/float64(steps)
			fillRect(canvas, walk.Rectangle{X: box.X + int(x) - line/2, Y: box.Y + int(y) - line/2, Width: line, Height: line}, walk.RGB(0xFF, 0xFF, 0xFF))
		}
	}
}

func fabs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func insetRect(r walk.Rectangle, d int) walk.Rectangle {
	return walk.Rectangle{X: r.X + d, Y: r.Y + d, Width: r.Width - 2*d, Height: r.Height - 2*d}
}

// strokeBox draws a 1 px frame just inside rect.
func strokeBox(canvas *walk.Canvas, r walk.Rectangle, color walk.Color, dpi int) {
	line := max(1, scalePixels(1, dpi))
	for _, edge := range []walk.Rectangle{
		{X: r.X, Y: r.Y, Width: r.Width, Height: line},
		{X: r.X, Y: r.Y + r.Height - line, Width: r.Width, Height: line},
		{X: r.X, Y: r.Y, Width: line, Height: r.Height},
		{X: r.X + r.Width - line, Y: r.Y, Width: line, Height: r.Height},
	} {
		fillRect(canvas, edge, color)
	}
}

// summary reads the top level: how many folders sync, and their size once
// every one is counted. Always-skipped folders are not counted.
func (t *folderTree) summary() string {
	total, synced := 0, 0
	capped := false
	var size int64
	known := t.sizes
	var excludedBelow func([]*treeNode) (int64, bool)
	excludedBelow = func(nodes []*treeNode) (int64, bool) {
		var sum int64
		ok := true
		for _, n := range nodes {
			if n.row.State == core.FolderExcluded && !n.row.Inherited {
				sum += n.size
				ok = ok && n.sized
				continue
			}
			s, k := excludedBelow(n.children)
			sum, ok = sum+s, ok && k
		}
		return sum, ok
	}
	for _, n := range t.roots {
		if n.row.State == core.FolderAlwaysSkipped {
			continue
		}
		total++
		if !t.enabled || n.row.State == core.FolderExcluded || n.row.State == core.FolderByPattern {
			continue
		}
		synced++
		known = known && n.sized
		capped = capped || n.capped
		size += n.size
		if n.row.State == core.FolderPartial {
			s, k := excludedBelow(n.children)
			size -= s
			known = known && k
		}
	}
	if total == 0 {
		return ""
	}
	if !t.enabled {
		return "Only files directly in the pair folder sync"
	}
	text := fmt.Sprintf("Syncing %d of %d folders", synced, total)
	if known && synced > 0 {
		over := ""
		if capped {
			over = "over "
		}
		text += " · " + over + core.FormatSize(max(0, size))
	}
	return text
}

var unsafeSizeofScrollInfo = unsafe.Sizeof(win.SCROLLINFO{})
