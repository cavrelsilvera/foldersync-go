package desktop

import (
	"runtime"
	"testing"
	"time"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"

	"foldersync/internal/core"
)

const lvmApproximateViewRect = win.LVM_FIRST + 64

// rowPitch is the height one more row adds to a table's list view.
func rowPitch(table *walk.TableView) int {
	list := win.GetWindow(table.Handle(), win.GW_CHILD)
	height := func(rows uintptr) int {
		return int(win.HIWORD(uint32(win.SendMessage(list, lvmApproximateViewRect, rows, 0xFFFFFFFF))))
	}
	return height(2) - height(1)
}

func buttonMargin(button *walk.PushButton) win.RECT {
	var margin win.RECT
	button.SendMessage(win.BCM_GETTEXTMARGIN, 0, uintptr(unsafe.Pointer(&margin)))
	return margin
}

// TestOwnSizesFollowTheMonitorScale steps the window across the virtual screen
// and, on each monitor, checks that row height and button padding match that
// monitor's DPI. With one scale on all monitors it only checks that scale.
func TestOwnSizesFollowTheMonitorScale(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	app, err := core.Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	d.window.Show()

	left := win.GetSystemMetrics(win.SM_XVIRTUALSCREEN)
	top := win.GetSystemMetrics(win.SM_YVIRTUALSCREEN)
	width := win.GetSystemMetrics(win.SM_CXVIRTUALSCREEN)
	height := win.GetSystemMetrics(win.SM_CYVIRTUALSCREEN)
	seen := map[win.HMONITOR]bool{}
	scales := map[int]bool{}
	for x := left; x < left+width; x += 400 {
		for y := top; y < top+height; y += 400 {
			win.SetWindowPos(d.window.Handle(), 0, x, y, 0, 0, win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_NOACTIVATE)
			monitor := win.MonitorFromWindow(d.window.Handle(), win.MONITOR_DEFAULTTONULL)
			if monitor == 0 || seen[monitor] {
				continue
			}
			seen[monitor] = true
			dpi := d.window.DPI()
			scales[dpi] = true
			for table, height := range map[*walk.TableView]int{
				d.transfers.table: transferRowHeight, d.activity.table: activityRowHeight,
			} {
				if got, want := rowPitch(table), scalePixels(height, dpi); got != want {
					t.Errorf("at %d DPI a row is %d px, want %d", dpi, got, want)
				}
			}
			if got, want := buttonMargin(d.syncAll), buttonTextMargin(dpi); got != want {
				t.Errorf("at %d DPI the button margin is %+v, want %+v", dpi, got, want)
			}
		}
	}
	t.Logf("%d monitors, scales seen: %v", len(seen), scales)
	if len(scales) < 2 {
		t.Skip("all monitors use one scale; a DPI change could not be exercised")
	}
}
