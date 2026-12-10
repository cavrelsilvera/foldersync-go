package core

import (
	"errors"
	"fmt"
	"os"
	"time"

	"foldersync/internal/remote"
)

// delivery is what a transfer recorded about a file it delivered, so the
// source can be checked again before Move source removes it.
type delivery struct {
	upload  bool
	size    int64
	source  os.FileInfo // upload: the local file as it was sent
	version string      // upload: the published server version; download: the server version fetched
	mtime   time.Time   // the source's modified date
	dateSet bool        // the destination shows mtime (false when the server cannot keep dates)
}

// noteDelivered remembers a file this run transferred and recorded in the
// sync history. Only those files can have their source moved.
func (r *run) noteDelivered(rel string, d delivery) {
	if !r.pair.MoveSource {
		return
	}
	r.mu.Lock()
	if r.delivered == nil {
		r.delivered = make(map[string]delivery)
	}
	r.delivered[rel] = d
	r.mu.Unlock()
}

func (r *run) takeDelivered(rel string) (delivery, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.delivered[rel]
	delete(r.delivered, rel)
	return d, ok
}

// errSourceChanged keeps a source that changed after its transfer.
var errSourceChanged = errors.New("the source changed after it was transferred")

// moveSource moves the source of a file this run uploaded or downloaded to
// trash, or deletes it when the pair asks for that, after checking both
// copies again. On any doubt the source stays where it is.
// moveSourceHook lets tests change files between a transfer and the check.
var moveSourceHook func(rel string)

func (r *run) moveSource(rel string, d delivery) {
	if moveSourceHook != nil {
		moveSourceHook(rel)
	}
	if err := r.ctx.Err(); err != nil {
		return
	}
	if err := r.verifyDelivery(rel, d); err != nil {
		r.warn("kept the source of %s: %v", rel, err)
		return
	}
	permanent := r.pair.DeleteSourcePermanently
	var err error
	switch {
	case d.upload && permanent:
		err = os.Remove(r.abs(rel))
	case d.upload:
		err = r.trashLocal(rel)
	case permanent:
		err = r.c.Delete(r.ctx, r.rpath(rel))
	default:
		err = r.trashRemote(rel)
	}
	if err != nil {
		r.warn("kept the source of %s: it could not be moved (%v)", rel, err)
		return
	}
	r.mu.Lock()
	r.sum.SourcesMoved++
	r.mu.Unlock()
	what, after := "Moved source to trash", "upload"
	if permanent {
		what = "Deleted source"
	}
	if !d.upload {
		after = "download"
	}
	r.info("%s after %s: %s", what, after, rel)
}

// verifyDelivery checks that the destination still holds the delivered file
// and that the source is the file that was sent.
func (r *run) verifyDelivery(rel string, d delivery) error {
	if d.upload {
		fi, err := os.Stat(r.abs(rel))
		if err != nil || !os.SameFile(fi, d.source) || fi.Size() != d.size || !fi.ModTime().Equal(d.mtime) {
			return errSourceChanged
		}
		cur, err := r.c.Stat(r.ctx, r.rpath(rel))
		if err != nil {
			return fmt.Errorf("could not check the server copy: %w", err)
		}
		if cur.IsDir || cur.Size != d.size || cur.Version() != d.version {
			return errors.New("the server copy does not match the uploaded file")
		}
		if d.dateSet && !sameDate(cur, d.mtime) {
			return errors.New("the server copy has another modified date")
		}
		return nil
	}
	fi, err := os.Stat(r.abs(rel))
	if err != nil || fi.IsDir() || fi.Size() != d.size || !fi.ModTime().Equal(d.mtime) {
		return errors.New("the local copy does not match the downloaded file")
	}
	cur, err := r.c.Stat(r.ctx, r.rpath(rel))
	if err != nil || cur.IsDir || cur.Version() != d.version {
		return errSourceChanged
	}
	return nil
}

// sameDate reports whether a server entry shows the modified date: the
// app's date record where the server keeps one, otherwise the server date
// to the second.
func sameDate(e remote.Entry, mtime time.Time) bool {
	if date, ok := stampMtime(e); ok {
		return date == mtime.UnixNano()
	}
	diff := e.ModTime.Sub(mtime)
	return diff > -time.Second && diff < time.Second
}
