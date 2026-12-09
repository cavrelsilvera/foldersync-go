package core

import (
	"fmt"
	"sync/atomic"
	"time"

	"foldersync/internal/sshfs"
)

const (
	// fileConnectionTries bounds the attempts of one transfer across reconnects.
	fileConnectionTries = 3
	// runReconnects bounds the new sessions one run opens after losing one.
	runReconnects = 5
)

// reconnectDelay grows with each reconnect of a run.
var reconnectDelay = 2 * time.Second

// OutOfSpaceError stops new uploads when the server folder has no room.
type OutOfSpaceError struct {
	Dir                  string
	Free, Need, Reserved int64
	Cause                error
}

func (e *OutOfSpaceError) Error() string {
	msg := fmt.Sprintf("the server is out of space: %s free in %s, this file needs %s", sizeText(e.Free), e.Dir, sizeText(e.Need))
	if e.Reserved > 0 {
		msg += fmt.Sprintf(" and uploads already running need %s more", sizeText(e.Reserved))
	}
	return msg + ". No new uploads start in this run; free space on the server, then sync again"
}

func (e *OutOfSpaceError) Unwrap() error { return e.Cause }

func sizeText(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d bytes", n)
}

// applyRetrying runs one file action. After a lost session it reconnects;
// transfers then resume from their partial files.
func (r *run) applyRetrying(a fileAction) error {
	for try := 1; ; try++ {
		var seen uint64
		if r.reconnector != nil {
			seen = r.reconnector.Generation()
		}
		err := r.applyOnce(a)
		if err == nil || r.ctx.Err() != nil || r.reconnector == nil || !isConnectionFailure(err) {
			return err
		}
		if !r.reconnect(seen, err) || try == fileConnectionTries || (a.k != kUpload && a.k != kDownload) {
			return err
		}
	}
}

// reconnect replaces the session generation seen once, for every worker
// that used it. False means the run must stop using the server.
func (r *run) reconnect(seen uint64, cause error) bool {
	r.reconnectMu.Lock()
	defer r.reconnectMu.Unlock()
	if r.lostConnection() != nil {
		return false
	}
	if r.reconnector.Generation() != seen {
		return true
	}
	if r.reconnects == runReconnects {
		r.setLost(fmt.Errorf("the SFTP connection was lost %d times in this run: %w", runReconnects+1, cause))
		return false
	}
	r.reconnects++
	r.info("the SFTP connection was lost (%v); reconnecting", cause)
	select {
	case <-time.After(time.Duration(r.reconnects) * reconnectDelay):
	case <-r.ctx.Done():
		return false
	}
	if err := r.reconnector.Reconnect(r.ctx, seen); err != nil {
		r.setLost(fmt.Errorf("the SFTP connection was lost and could not be restored: %w", err))
		return false
	}
	r.info("reconnected to the SFTP server")
	return true
}

func (r *run) setLost(err error) {
	r.mu.Lock()
	r.lost = err
	r.mu.Unlock()
}

func (r *run) lostConnection() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lost
}

// skipAfterStop counts an action that does not start after the run lost its
// connection, or an upload after the server ran out of space.
func (r *run) skipAfterStop(a fileAction) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lost != nil || (a.k == kUpload && r.noSpace != nil) {
		r.skipped++
		return true
	}
	return false
}

// noteOutOfSpace reports the first full server once; uploads that fail
// with it afterwards count as stopped.
func (r *run) noteOutOfSpace(full *OutOfSpaceError, rel string) {
	r.mu.Lock()
	first := r.noSpace == nil
	if first {
		r.noSpace = full
		r.sum.Errors++
	} else {
		r.skipped++
	}
	r.mu.Unlock()
	if first {
		r.logf("error", fmt.Sprintf("%s: %v", rel, full))
	}
}

// reserveSpace checks that dir has room for the rest of this upload and of
// the uploads already running. Servers without statvfs are not checked.
func (r *run) reserveSpace(dir, tmp string, size int64, sent *atomic.Int64) (func(), error) {
	if r.space == nil || size < sshfs.PipelineThreshold {
		return func() {}, nil
	}
	if partial, err := r.c.Stat(r.ctx, tmp); err == nil && !partial.IsDir && partial.Size <= size {
		sent.Store(partial.Size)
	}
	need := size - sent.Load()
	r.mu.Lock()
	var reserved int64
	for other, total := range r.uploading {
		reserved += max(0, total-other.Load())
	}
	r.uploading[sent] = size
	r.mu.Unlock()
	release := func() {
		r.mu.Lock()
		delete(r.uploading, sent)
		r.mu.Unlock()
	}
	free, ok, err := r.space.FreeSpace(dir)
	if err != nil || !ok || free >= reserved+need {
		return release, nil
	}
	release()
	return nil, &OutOfSpaceError{Dir: dir, Free: free, Need: need, Reserved: reserved}
}

// outOfSpace explains a failed upload write when the folder is full.
func (r *run) outOfSpace(dir string, need int64, cause error) error {
	if r.space == nil || isConnectionFailure(cause) {
		return cause
	}
	free, ok, err := r.space.FreeSpace(dir)
	if err != nil || !ok || free >= need {
		return cause
	}
	return &OutOfSpaceError{Dir: dir, Free: free, Need: need, Cause: cause}
}

// stopNotice reports what a stop left out. A lost connection ends the run.
func (r *run) stopNotice() error {
	r.mu.Lock()
	skipped, lost, full := r.skipped, r.lost, r.noSpace
	r.mu.Unlock()
	if lost != nil {
		if skipped > 0 {
			r.info("%d more files were not synced because the connection was lost", skipped)
		}
		return lost
	}
	if full != nil && skipped > 0 {
		r.info("%d more uploads stopped or did not start because the server is out of space", skipped)
	}
	return nil
}
