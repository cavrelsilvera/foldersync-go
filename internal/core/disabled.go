package core

import (
	"errors"

	"foldersync/internal/config"
)

// ErrPairDisabled refuses a sync request for a disabled pair.
var ErrPairDisabled = errors.New("this folder pair is inactive. Set it to Active to sync")

// SetDisabled turns a pair off or on. A disabled pair never syncs: its queued
// run is dropped and a running sync stops the way Pause all stops it, so
// partial files resume later. Enabling does not start a run by itself.
func (a *App) SetDisabled(id string, disabled bool) error {
	name := ""
	err := a.cfg.Update(func(c *config.Config) error {
		for i := range c.Pairs {
			if c.Pairs[i].ID == id {
				c.Pairs[i].Disabled = disabled
				name = c.Pairs[i].Name
				return nil
			}
		}
		return errors.New("folder pair not found")
	})
	if err != nil {
		return err
	}
	a.mu.Lock()
	if disabled {
		a.stopPairLocked(id)
	} else {
		a.wakeWorker()
	}
	a.mu.Unlock()
	if disabled {
		a.Log(name, "info", "folder pair disabled")
	} else {
		a.Log(name, "info", "folder pair enabled")
	}
	return nil
}

// stopPairLocked drops a pair's pending work and stops its running sync.
// The caller holds a.mu.
func (a *App) stopPairLocked(id string) {
	delete(a.trigger, id)
	delete(a.changed, id)
	a.st(id).Queued = false
	if a.runningID == id && a.runCancel != nil {
		a.pauseInterrupted = true
		a.runCancel()
	}
}
