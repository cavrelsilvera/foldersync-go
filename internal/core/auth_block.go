package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/remote"
)

// AuthBlockedText is shown on every pair whose connection login failed.
const AuthBlockedText = "Login failed - update the password. Automatic sync stopped to avoid locking the account."

// authBlockFile keeps login-failed connections across restarts, so a restart
// does not try the rejected password again.
const authBlockFile = "auth-blocked.json"

// IsAuthFailure reports whether err is a sign-in the server rejected.
func IsAuthFailure(err error) bool {
	return err != nil && errors.Is(err, remote.ErrAuthFailed)
}

// authKey identifies the account: pairs on the same protocol, host and user
// share a login and are blocked together.
func authKey(profile config.Connection) string {
	return profile.Protocol + "\x00" + connectionTarget(profile)
}

func (a *App) pairAuthKey(cfg config.Config, p config.Pair) (string, bool) {
	profile, ok := findConnection(cfg, p.Protocol(), p.ConnectionID)
	if !ok || connectionAddress(profile) == "" {
		return "", false
	}
	return authKey(profile), true
}

// authBlockedLocked reports whether automatic runs of p are stopped. Holds a.mu.
func (a *App) authBlockedLocked(cfg config.Config, p config.Pair) bool {
	if len(a.authBlocked) == 0 {
		return false
	}
	key, ok := a.pairAuthKey(cfg, p)
	return ok && !a.authBlocked[key].IsZero()
}

func loadAuthBlocks(dir string) map[string]time.Time {
	blocks := map[string]time.Time{}
	if data, err := os.ReadFile(filepath.Join(dir, authBlockFile)); err == nil {
		_ = json.Unmarshal(data, &blocks)
	}
	return blocks
}

// saveAuthBlocksLocked writes the block list. Holds a.mu.
func (a *App) saveAuthBlocksLocked() {
	name := filepath.Join(a.Dir, authBlockFile)
	var err error
	if len(a.authBlocked) == 0 {
		err = os.Remove(name)
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	} else if data, merr := json.Marshal(a.authBlocked); merr != nil {
		err = merr
	} else {
		err = os.WriteFile(name, data, 0o600)
	}
	if err != nil {
		a.Log("", "warn", "could not save the login-failed list: "+err.Error())
	}
}

// blockAuthLocked stops automatic runs and server retries for every pair on
// the account of p after its login failed. Holds a.mu.
func (a *App) blockAuthLocked(cfg config.Config, p config.Pair) {
	key, ok := a.pairAuthKey(cfg, p)
	if !ok {
		return
	}
	for _, other := range cfg.Pairs {
		if k, ok := a.pairAuthKey(cfg, other); ok && k == key {
			a.clearRetry(other.ID)
			delete(a.changed, other.ID)
			if _, queued := a.trigger[other.ID]; queued && other.ID != p.ID {
				delete(a.trigger, other.ID) // each would sign in again
				a.st(other.ID).Queued = false
			}
		}
	}
	if !a.authBlocked[key].IsZero() {
		return
	}
	a.authBlocked[key] = time.Now()
	a.saveAuthBlocksLocked()
	a.Log(p.Name, "error", AuthBlockedText)
}

// unblockAuthLocked lets automatic sync use the account again. Holds a.mu.
func (a *App) unblockAuthLocked(key, pair, why string) {
	if a.authBlocked[key].IsZero() {
		return
	}
	delete(a.authBlocked, key)
	a.saveAuthBlocksLocked()
	a.Log(pair, "info", "Automatic sync resumed: "+why)
}

// noteAuthResult records the login outcome of a finished run. Holds a.mu.
func (a *App) noteAuthResult(cfg config.Config, p config.Pair, sum Summary, err error, s *PairStatus) {
	if IsAuthFailure(err) {
		a.blockAuthLocked(cfg, p)
		s.ErrorText = AuthBlockedText
		return
	}
	if err == nil || sum.remoteScanned {
		if key, ok := a.pairAuthKey(cfg, p); ok {
			a.unblockAuthLocked(key, p.Name, "the server accepted the login")
		}
	}
}

// connectionSavedAuth clears the block of an account whose connection the
// user saved, as the password or user may have changed.
func (a *App) connectionSavedAuth(profiles ...config.Connection) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, profile := range profiles {
		if connectionAddress(profile) != "" {
			a.unblockAuthLocked(authKey(profile), profile.Name, "the connection was saved")
		}
	}
}

// authStatusLocked marks the view of a blocked pair, also one that shares the
// account and has not run since. Holds a.mu.
func (a *App) authStatusLocked(cfg config.Config, p config.Pair, s PairStatus) PairStatus {
	if !a.authBlockedLocked(cfg, p) {
		return s
	}
	s.AuthFailed, s.ErrorText = true, AuthBlockedText
	if s.LastError == "" {
		s.LastError = remote.ErrAuthFailed.Error()
	}
	return s
}
