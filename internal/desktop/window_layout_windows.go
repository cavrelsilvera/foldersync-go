package desktop

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

const (
	minimumWindowWidth   = 1200
	minimumWindowHeight  = 730
	windowLayoutFilename = "window-layout.json"
)

type windowLayout struct {
	X         int32          `json:"x"`
	Y         int32          `json:"y"`
	Width     int            `json:"width"`
	Height    int            `json:"height"`
	Maximized bool           `json:"maximized,omitempty"`
	Columns   map[string]int `json:"columns,omitempty"` // from the old pair table; ignored
	// UserSized: the user resized or maximized the window, so FolderSync no
	// longer fits its width to the folder pairs.
	UserSized bool `json:"userSized,omitempty"`
	// TransferSort is the Transfers column the user sorted by.
	TransferSort *transferSort `json:"transferSort,omitempty"`
	// CloseAction is what the close button does: "", "minimize" or "exit".
	CloseAction string `json:"closeAction,omitempty"`
	// Editor is the pair editor size the user chose, at 96 DPI.
	Editor walk.Size `json:"editor,omitempty"`
}

func placeDialogOnOwnerMonitor(dialog *walk.Dialog, owner walk.Form) {
	styleDialog(dialog)
	// Walk centers over the owner but clamps to the dialog's current monitor.
	// Move the hidden dialog first so both calculations use the same monitor.
	monitor := win.MonitorFromWindow(owner.Handle(), win.MONITOR_DEFAULTTONEAREST)
	info := win.MONITORINFO{}
	info.CbSize = uint32(unsafe.Sizeof(info))
	if win.GetMonitorInfo(monitor, &info) {
		win.SetWindowPos(dialog.Handle(), 0, info.RcWork.Left, info.RcWork.Top, 0, 0,
			win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_NOACTIVATE)
	}
}

// layoutState tracks the window size so a size the user chose is kept.
type layoutState struct {
	userSized bool
	maximized bool
	size      walk.Size // normal size at 96 DPI
	adjusting bool      // FolderSync itself is resizing the window
	dirty     bool
	fitted    bool // the startup width fit ran
	settled   bool // startup sizing is over; later changes are the user's
}

// autoWidthPercent caps the automatic width at this share of the work area.
const autoWidthPercent = 65

// autoWindowWidth fits the content plus the window chrome, between the
// minimum width and autoWidthPercent of the work area.
func autoWindowWidth(content, chrome, minimum, work int) int {
	return max(minimum, min(content+chrome, work*autoWidthPercent/100))
}

// clampToWork moves r onto the work area, shrinking it if it is larger.
func clampToWork(r, work win.RECT) win.RECT {
	w := min(r.Right-r.Left, work.Right-work.Left)
	h := min(r.Bottom-r.Top, work.Bottom-work.Top)
	x := max(work.Left, min(r.Left, work.Right-w))
	y := max(work.Top, min(r.Top, work.Bottom-h))
	return win.RECT{Left: x, Top: y, Right: x + w, Bottom: y + h}
}

var monitorFromRect = windows.NewLazySystemDLL("user32.dll").NewProc("MonitorFromRect")

// monitorNear returns the monitor nearest to r, in screen coordinates.
func monitorNear(r win.RECT) (win.MONITORINFO, bool) {
	monitor, _, _ := monitorFromRect.Call(uintptr(unsafe.Pointer(&r)), win.MONITOR_DEFAULTTONEAREST)
	info := win.MONITORINFO{}
	info.CbSize = uint32(unsafe.Sizeof(info))
	return info, monitor != 0 && win.GetMonitorInfo(win.HMONITOR(monitor), &info)
}

// onScreen keeps a saved rectangle (workspace coordinates) on a monitor
// that is still connected.
func onScreen(r win.RECT) win.RECT {
	info, ok := monitorNear(r)
	if !ok {
		return r
	}
	// Workspace coordinates are offset by the taskbar from screen coordinates.
	dx, dy := info.RcWork.Left-info.RcMonitor.Left, info.RcWork.Top-info.RcMonitor.Top
	screen := clampToWork(win.RECT{Left: r.Left + dx, Top: r.Top + dy, Right: r.Right + dx, Bottom: r.Bottom + dy}, info.RcWork)
	return win.RECT{Left: screen.Left - dx, Top: screen.Top - dy, Right: screen.Right - dx, Bottom: screen.Bottom - dy}
}

func (d *desktop) restoreWindowLayout() (bool, error) {
	file := filepath.Join(d.app.Dir, windowLayoutFilename)
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var saved windowLayout
	if err := json.Unmarshal(data, &saved); err != nil {
		return false, err
	}
	if slices.Contains(closeActions, saved.CloseAction) {
		d.closeAction = saved.CloseAction
	}
	d.editorSize = saved.Editor
	if s := saved.TransferSort; s != nil && s.Column >= startOrder.Column && s.Column <= transferStatusColumn {
		d.transfers.sort = *s
	}
	if saved.Width <= 0 || saved.Height <= 0 || saved.Width > 32768 || saved.Height > 32768 {
		return false, nil
	}

	size := walk.SizeFrom96DPI(walk.Size{
		Width: max(saved.Width, minimumWindowWidth), Height: max(saved.Height, minimumWindowHeight),
	}, d.window.DPI())
	const maxCoordinate = 1<<31 - 1
	if int64(saved.X)+int64(size.Width) > maxCoordinate || int64(saved.Y)+int64(size.Height) > maxCoordinate {
		return false, nil
	}
	// Both placement calls use workspace coordinates, including taskbar offsets.
	placement := win.WINDOWPLACEMENT{
		ShowCmd: win.SW_HIDE,
		RcNormalPosition: onScreen(win.RECT{
			Left: saved.X, Top: saved.Y,
			Right: saved.X + int32(size.Width), Bottom: saved.Y + int32(size.Height),
		}),
	}
	placement.Length = uint32(unsafe.Sizeof(placement))
	if !win.SetWindowPlacement(d.window.Handle(), &placement) {
		return false, errors.New("Windows could not restore the window bounds")
	}
	d.layout.userSized = saved.UserSized
	return saved.Maximized, nil
}

// fitWidth widens the window so the folder pairs show in full, up to
// autoWidthPercent of the monitor. It never narrows the window and leaves
// a size the user chose alone.
func (d *desktop) fitWidth() {
	h := d.window.Handle()
	if d.layout.userSized || win.IsIconic(h) || win.IsZoomed(h) || len(d.cards.cards) == 0 {
		return
	}
	need := d.cards.neededFaceWidth()
	face := d.cards.cards[0].face.BoundsPixels().Width
	var bounds win.RECT
	if need <= 0 || face <= 0 || !win.GetWindowRect(h, &bounds) {
		return
	}
	info, ok := monitorNear(bounds)
	if !ok {
		return
	}
	width := int(bounds.Right - bounds.Left)
	minimum := walk.IntFrom96DPI(minimumWindowWidth, d.window.DPI())
	target := autoWindowWidth(need, width-face, minimum, int(info.RcWork.Right-info.RcWork.Left))
	if target <= width {
		return
	}
	r := clampToWork(win.RECT{Left: bounds.Left, Top: bounds.Top, Right: bounds.Left + int32(target), Bottom: bounds.Bottom}, info.RcWork)
	d.layout.adjusting = true
	win.SetWindowPos(h, 0, r.Left, r.Top, r.Right-r.Left, r.Bottom-r.Top, win.SWP_NOZORDER|win.SWP_NOACTIVATE)
	d.layout.adjusting = false
	d.noteSize()
}

// fitOnce runs fitWidth once the window has its first layout, which walk
// only does after the message loop starts.
func (d *desktop) fitOnce() {
	if d.layout.fitted || len(d.cards.cards) == 0 || d.cards.cards[0].face.BoundsPixels().Width <= 0 {
		return
	}
	d.layout.fitted = true
	d.fitWidth()
}

// noteSize records the current size without treating it as the user's.
func (d *desktop) noteSize() {
	if !win.IsZoomed(d.window.Handle()) {
		d.layout.size = walk.SizeTo96DPI(d.window.SizePixels(), d.window.DPI())
	}
}

// boundsChanged marks a resize or maximize by the user and schedules a save.
func (d *desktop) boundsChanged() {
	h := d.window.Handle()
	if d.layout.adjusting || !d.ready || !win.IsWindowVisible(h) || win.IsIconic(h) {
		return
	}
	if !d.layout.settled {
		d.noteSize()
		return
	}
	maximized := win.IsZoomed(h)
	size := walk.SizeTo96DPI(d.window.SizePixels(), d.window.DPI())
	resized := !maximized && (abs(size.Width-d.layout.size.Width) > 2 || abs(size.Height-d.layout.size.Height) > 2)
	if maximized != d.layout.maximized || resized {
		d.layout.userSized = true
	}
	d.layout.maximized = maximized
	d.noteSize()
	d.layout.dirty = true
}

func abs(n int) int { return max(n, -n) }

// saveLayoutIfChanged runs on the status tick, so a drag saves once it ends.
func (d *desktop) saveLayoutIfChanged() {
	if !d.layout.dirty {
		return
	}
	d.layout.dirty = false
	if err := d.saveWindowLayout(); err != nil {
		d.app.Log("", "warn", "could not save the window layout: "+err.Error())
	}
}

func (d *desktop) saveWindowLayout() error {
	var placement win.WINDOWPLACEMENT
	placement.Length = uint32(unsafe.Sizeof(placement))
	if !win.GetWindowPlacement(d.window.Handle(), &placement) {
		return errors.New("Windows could not read the window bounds")
	}
	bounds := placement.RcNormalPosition
	size := walk.SizeTo96DPI(walk.Size{Width: int(bounds.Right - bounds.Left), Height: int(bounds.Bottom - bounds.Top)}, d.window.DPI())
	saved := windowLayout{
		X: bounds.Left, Y: bounds.Top, Width: size.Width, Height: size.Height,
		Maximized:   placement.ShowCmd == win.SW_SHOWMAXIMIZED || placement.Flags&win.WPF_RESTORETOMAXIMIZED != 0,
		UserSized:   d.layout.userSized,
		CloseAction: d.closeAction,
		Editor:      d.editorSize,
	}
	if d.transfers.sort != startOrder {
		sort := d.transfers.sort
		saved.TransferSort = &sort
	}
	data, err := json.MarshalIndent(saved, "", "  ")
	if err != nil {
		return err
	}
	file := filepath.Join(d.app.Dir, windowLayoutFilename)
	tmp := file + ".tmp"
	defer os.Remove(tmp)
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

// returnFromTray shows the window without counting the resizes on the way
// as the user's, then fits the width again if the user never sized it.
func (d *desktop) returnFromTray(show func()) {
	d.layout.adjusting = true
	show()
	d.layout.adjusting = false
	d.noteSize()
	d.fitWidth()
}
