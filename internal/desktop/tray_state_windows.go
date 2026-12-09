package desktop

import (
	"fmt"
	"time"

	"github.com/lxn/walk"

	"foldersync/internal/core"
)

// trayStatus is what the tray icon and its tooltip show.
type trayStatus struct {
	kind trayKind
	tip  string
}

// trayActivity is the progress of the syncs in flight.
type trayActivity struct {
	files       int   // files moving now
	done, total int64 // bytes of the running syncs
}

// trayStatusFor sums up every pair for the tray. Problems on active pairs
// come first, then work in progress, then the quiet states.
func trayStatusFor(pairs []core.PairView, paused bool, activity trayActivity) trayStatus {
	active, busy := 0, false
	var attention, failed *core.PairView
	for i := range pairs {
		p := &pairs[i]
		if p.Disabled {
			continue
		}
		active++
		st := p.Status
		switch {
		case st.Running || st.Queued:
			busy = true
		case (!st.RetryAt.IsZero() || st.NeedsConfirm) && attention == nil:
			attention = p
		case st.LastError != "" && failed == nil:
			failed = p
		}
	}
	switch {
	case paused:
		return trayStatus{trayIdle, "FolderSync — paused"}
	case busy:
		tip := "FolderSync — syncing"
		if activity.files > 0 {
			tip = fmt.Sprintf("Syncing %s", plural(activity.files, "file"))
			if activity.total > 0 {
				tip += fmt.Sprintf(" · %d%%", activity.done*100/activity.total)
			}
		}
		return trayStatus{traySyncing, tip}
	case attention != nil && attention.Status.NeedsConfirm:
		return trayStatus{trayAttention, attention.Name + ": deletions are waiting for your approval"}
	case attention != nil:
		return trayStatus{trayAttention, fmt.Sprintf("%s: server unavailable, retrying at %s",
			attention.Name, attention.Status.RetryAt.Local().Format(core.ShortClockLayout))}
	case failed != nil:
		return trayStatus{trayError, failed.Name + ": needs attention"}
	case active == 0:
		return trayStatus{trayIdle, "FolderSync — no active folder pairs"}
	}
	return trayStatus{traySynced, "FolderSync — all synced"}
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// trayActivityNow reads the files moving now and the bytes of running syncs.
func (d *desktop) trayActivityNow() trayActivity {
	var a trayActivity
	for _, t := range d.app.Transfers() {
		if !t.Queued && t.Finished.IsZero() {
			a.files++
		}
	}
	for _, p := range d.pairs {
		if done, total, ok := runProgress(d.app, p.ID); ok && p.Status.Running {
			a.done += done
			a.total += total
		}
	}
	return a
}

// trayFrameRate is how often the turning ring steps while files move.
const trayFrameRate = 100 * time.Millisecond

// setStatus shows a new state: a static icon, or the turning ring while
// syncing. The ticker exists only while syncing.
func (t *desktopTray) setStatus(s trayStatus) {
	if s == t.status {
		return
	}
	t.status = s
	if t.notify != nil {
		t.notify.SetToolTip(trimTip(s.tip))
	}
	if s.kind == traySyncing {
		t.startTurning()
	} else {
		t.stopTurning()
	}
	t.showFrame()
}

// Windows cuts tray tooltips at 127 characters.
func trimTip(tip string) string {
	if r := []rune(tip); len(r) > 127 {
		return string(r[:126]) + "…"
	}
	return tip
}

func (t *desktopTray) startTurning() {
	if t.ticker != nil {
		return
	}
	t.ticker = time.NewTicker(trayFrameRate)
	ticks, stop := t.ticker.C, make(chan struct{})
	t.stopTicks = stop
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-ticks:
				t.sync(func() {
					if t.ticker == nil {
						return
					}
					t.frame = (t.frame + 1) % trayFrames
					t.showFrame()
				})
			}
		}
	}()
}

func (t *desktopTray) stopTurning() {
	if t.ticker == nil {
		return
	}
	t.ticker.Stop()
	close(t.stopTicks)
	t.ticker, t.stopTicks, t.frame = nil, nil, 0
}

// turning reports whether the animation ticker runs.
func (t *desktopTray) turning() bool { return t.ticker != nil }

// showFrame sets the icon for the current state and frame.
func (t *desktopTray) showFrame() {
	if t.notify == nil {
		return
	}
	frame := 0
	if t.status.kind == traySyncing {
		frame = t.frame
	}
	if icon := t.icons[trayIconKey{t.status.kind, frame}]; icon != nil {
		t.notify.SetIcon(icon)
	}
}

type trayIconKey struct {
	kind  trayKind
	frame int
}

// renderIcons draws every state and frame for a look, once per theme or
// DPI change.
func renderIcons(look trayLook) (map[trayIconKey]*walk.Icon, error) {
	ink := inkOnDark
	if look.light {
		ink = inkOnLight
	}
	size := scalePixels(16, look.dpi)
	icons := map[trayIconKey]*walk.Icon{}
	add := func(key trayIconKey, phase float64) error {
		icon, err := walk.NewIconFromImageForDPI(drawTrayMark(size, ink, phase, key.kind), look.dpi)
		if err != nil {
			disposeIcons(icons)
			return err
		}
		icons[key] = icon
		return nil
	}
	for _, kind := range []trayKind{traySynced, trayAttention, trayError, trayIdle} {
		if err := add(trayIconKey{kind, 0}, 0); err != nil {
			return nil, err
		}
	}
	for f := 0; f < trayFrames; f++ {
		if err := add(trayIconKey{traySyncing, f}, float64(f)*3.141592653589793/trayFrames); err != nil {
			return nil, err
		}
	}
	return icons, nil
}

func disposeIcons(icons map[trayIconKey]*walk.Icon) {
	for _, icon := range icons {
		icon.Dispose()
	}
}
