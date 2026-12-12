package core

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"path"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/dav"
	"foldersync/internal/localfs"
)

// retryDelays is the wait before each retry of a run that failed because
// the server was unavailable; the last delay repeats.
var retryDelays = []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute}

// retryTick is how often the worker looks for due retries.
var retryTick = 5 * time.Second

// probeTimeout bounds the reachability check before a retry.
const probeTimeout = 20 * time.Second

type retryState struct {
	attempt int
	at      time.Time // next check
	ready   bool      // the server answered; run now
	mode    syncMode
}

func retryDelay(attempt int) time.Duration {
	return retryDelays[min(attempt, len(retryDelays)-1)]
}

// serverUnavailable reports whether err looks like the server being down or
// starting up rather than a problem with the pair or its files.
func (a *App) serverUnavailable(pair config.Pair, err error) bool {
	if err == nil || IsAuthFailure(err) {
		return false // retrying a rejected login can lock the account
	}
	var alert tls.AlertError
	var header tls.RecordHeaderError
	if isConnectionFailure(err) || errors.As(err, &alert) || errors.As(err, &header) {
		return true
	}
	var share *localfs.RootError
	if errors.As(err, &share) {
		// An offline share comes back by itself; a refused sign-in does not.
		return !friendlyErrnoIs(err, errLogonFailure, errAccountRestricted, errSessionConflict, 5) && !errors.Is(err, os.ErrPermission)
	}
	var status *dav.StatusError
	if !errors.As(err, &status) {
		return false
	}
	switch {
	case status.Code == 408 || status.Code == 429 || status.Code >= 500:
		return true
	case status.Code >= 400 && status.Code < 500 && path.Clean("/"+status.Path) == path.Clean("/"+pair.Remote):
		// A remote folder that synced before and now fails right away is
		// most likely a server that is still starting.
		state, err := a.db.Load(pair.ID)
		return err == nil && len(state) > 0
	}
	return false
}

// noteRunForRetry schedules or clears the retry after a run. Holds a.mu.
func (a *App) noteRunForRetry(pair config.Pair, mode syncMode, err error, s *PairStatus, now time.Time) {
	if !a.serverUnavailable(pair, err) {
		a.clearRetry(pair.ID)
		return
	}
	r := a.retry[pair.ID]
	if r == nil {
		if mode == manualSyncWithDeletes {
			mode = manualSync // delete approval was for one run
		}
		r = &retryState{attempt: -1, mode: mode}
		a.retry[pair.ID] = r
	}
	a.scheduleRetry(r, s, now)
}

func (a *App) scheduleRetry(r *retryState, s *PairStatus, now time.Time) {
	r.attempt++
	r.ready = false
	r.at = now.Add(retryDelay(r.attempt))
	s.RetryAt, s.RetryTried = r.at, now
}

// clearRetry stops retrying a pair. Holds a.mu.
func (a *App) clearRetry(id string) {
	if a.retry[id] == nil {
		return
	}
	delete(a.retry, id)
	if s := a.status[id]; s != nil {
		s.RetryAt, s.RetryTried = time.Time{}, time.Time{}
	}
}

// dueRetry returns a pair whose retry is due and drops retries for pairs
// that were removed or set inactive. Holds a.mu.
func (a *App) dueRetry(cfg config.Config, now time.Time) (*config.Pair, *retryState) {
	for id := range a.retry {
		if p, ok := a.findPair(id); !ok || p.Disabled || a.authBlockedLocked(cfg, p) {
			a.clearRetry(id)
		}
	}
	for i := range cfg.Pairs {
		p := &cfg.Pairs[i]
		r := a.retry[p.ID]
		if r != nil && a.hold[p.ID] == 0 && (r.ready || !now.Before(r.at)) {
			return p, r
		}
	}
	return nil, nil
}

// probeServer is the cheap check before a retry: open the pair's remote folder.
// It reports whether the full run should start: the server answered, or it
// failed in a way that is not about being unavailable, so the run records it.
// A rejected login is returned so the caller stops instead of logging in again.
func (a *App) probeServer(ctx context.Context, cfg config.Config, pair config.Pair) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	c, err := a.client(ctx, cfg, pair.Protocol(), pair.ConnectionID)
	if err == nil {
		defer c.Close()
		_, err = c.Stat(ctx, pair.Remote)
	}
	return ctx.Err() == nil && !a.serverUnavailable(pair, err), err
}

// RetryNow checks the server for a pair that is waiting to retry, without
// waiting for the next retry time.
func (a *App) RetryNow(id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	r := a.retry[id]
	if r == nil {
		return fmt.Errorf("this folder pair is not waiting for the server")
	}
	r.at = time.Time{}
	a.wakeWorker()
	return nil
}

// SetRetryTiming shortens the retry schedule for tests in other packages and
// returns a function that restores it.
func SetRetryTiming(delays []time.Duration, tick time.Duration) (restore func()) {
	oldDelays, oldTick := retryDelays, retryTick
	retryDelays, retryTick = delays, tick
	return func() { retryDelays, retryTick = oldDelays, oldTick }
}
