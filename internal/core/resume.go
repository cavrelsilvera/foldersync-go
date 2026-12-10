package core

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"foldersync/internal/remote"
	"foldersync/internal/sshfs"
)

const resumePrefix = internalPrefix + "resume-"
const resumeRetention = 7 * 24 * time.Hour

func (r *run) partialOwner() string {
	h := sha256.New()
	fmt.Fprintf(h, "%q|%q|%q|%q|%q", r.machine, r.pair.ID, r.resume.ResumeScope(), r.pair.Local, r.pair.Remote)
	return resumePrefix + fmt.Sprintf("%x-", h.Sum(nil)[:12])
}

func (r *run) resumeName(direction, rel, version string) string {
	// The current version keeps its partial across restarts. A source edit
	// starts a new partial, without mixing bytes from different versions.
	h := sha256.New()
	fmt.Fprintf(h, "%q|%q|%q", direction, rel, version)
	return r.resumeOwner + fmt.Sprintf("%x", h.Sum(nil)[:16])
}

func (r *run) touchPartial(name string) string {
	r.mu.Lock()
	r.activePartials[name] = true
	r.mu.Unlock()
	return name
}

func (r *run) expirePartials(local, nas []string) {
	if r.resume == nil || r.ctx.Err() != nil {
		return
	}
	for _, file := range local {
		if r.abandonedPartial(filepath.Base(file)) {
			os.Remove(file)
		}
	}
	for _, file := range nas {
		if r.abandonedPartial(path.Base(file)) {
			r.c.Delete(r.ctx, file)
		}
	}
}

func (r *run) abandonedPartial(name string) bool {
	return r.resumeOwner != "" && len(name) == len(r.resumeOwner)+32 && strings.HasPrefix(name, r.resumeOwner) && !r.activePartials[name]
}

func (r *run) downloadTemp(rel, dest string, rit ritem, progress *transferProgress) (string, error) {
	if r.resume == nil {
		tmp := filepath.Join(filepath.Dir(dest), randName())
		body, _, err := r.c.Get(r.ctx, r.rpath(rel))
		if err != nil {
			return "", err
		}
		defer body.Close()
		out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return "", err
		}
		return tmp, copyDownload(out, body, 0, rit.Size, false, progress)
	}

	name := r.resumeName("download", rel, fmt.Sprintf("%q|%q", dest, rit.Ver))
	tmp := filepath.Join(filepath.Dir(dest), r.touchPartial(name))
	out, offset, err := openDownloadPartial(tmp, rit.Size)
	if err != nil {
		return "", err
	}
	progress.startAt(offset)
	body, size, err := r.resume.GetFrom(r.ctx, r.rpath(rel), offset)
	if err != nil {
		out.Close()
		return tmp, err
	}
	defer body.Close()
	if size != rit.Size {
		out.Close()
		return tmp, errors.New("the server file changed size before the download")
	}
	if offset > 0 {
		r.info("resuming download of %s from byte %d", rel, offset)
	}
	return tmp, copyDownload(out, io.LimitReader(body, size-offset), offset, size, true, progress)
}

func openDownloadPartial(tmp string, size int64) (*os.File, int64, error) {
	before, err := os.Lstat(tmp)
	if os.IsNotExist(err) {
		out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		return out, 0, err
	}
	if err != nil {
		return nil, 0, err
	}
	if !before.Mode().IsRegular() || before.Size() > size {
		return nil, 0, errors.New("the local partial file has an unexpected type or size")
	}
	out, err := os.OpenFile(tmp, os.O_WRONLY, 0)
	if err != nil {
		return nil, 0, err
	}
	opened, err := out.Stat()
	if err != nil || !os.SameFile(before, opened) || opened.Size() != before.Size() {
		out.Close()
		return nil, 0, errors.Join(err, errors.New("the local partial file changed before resuming"))
	}
	offset, err := out.Seek(before.Size(), io.SeekStart)
	if err != nil {
		out.Close()
		return nil, 0, err
	}
	return out, offset, nil
}

func copyDownload(out *os.File, body io.Reader, offset, size int64, keep bool, progress *transferProgress) error {
	var writer io.Writer = out
	if progress != nil {
		writer = downloadProgressWriter{out, progress}
	}
	n, err := io.Copy(writer, body)
	if keep {
		err = errors.Join(err, out.Sync())
	}
	err = errors.Join(err, out.Close())
	if err == nil && offset+n != size {
		return fmt.Errorf("download incomplete: got %d of %d bytes", offset+n, size)
	}
	return err
}

func (r *run) uploadTemp(rel, dir string, f *os.File, size int64, date time.Time, progress *transferProgress) (string, error) {
	if r.resume == nil {
		tmp := path.Join(dir, randName())
		var reader io.Reader = f
		if progress != nil {
			reader = uploadProgressReader{f, progress}
		}
		return tmp, r.c.Put(r.ctx, tmp, reader, size, date)
	}
	resume := r.uploadsResume()
	var tmp string
	if resume {
		var err error
		if tmp, err = r.uploadPartialPath(dir, rel, size, date); err != nil {
			return "", err
		}
		if fresh := r.freshPartial(rel); fresh != "" {
			tmp = path.Join(dir, fresh)
		}
	} else {
		r.abandonResumePartials(dir, rel, size, date)
		tmp = path.Join(dir, r.newFreshPartial(rel))
	}
	sent := &atomic.Int64{}
	release, err := r.reserveSpace(dir, tmp, size, sent)
	if err != nil {
		return tmp, err
	}
	defer release()
	first := true
	report := func(offset int64) {
		sent.Store(offset)
		if first {
			first = false
			progress.startAt(offset)
			if offset > 0 {
				r.info("resuming upload of %s from byte %d", rel, offset)
			}
		}
		progress.setBytes(offset)
	}
	_, err = r.resume.PutPartial(r.ctx, tmp, f, size, date, report)
	var reopen *sshfs.ReopenError
	if errors.As(err, &reopen) && sshfs.Refused(err) && r.ctx.Err() == nil {
		// A write-once server, or one that still holds the lost session's handle.
		r.stopUploadResume(reopen.Reason())
		r.abandon(tmp)
		r.info("This server doesn't allow resuming an interrupted upload, so FolderSync started %s again from the beginning (details: %s)", rel, reopen.Reason())
		tmp = path.Join(dir, r.newFreshPartial(rel))
		sent.Store(0)
		first = true
		_, err = r.resume.PutPartial(r.ctx, tmp, f, size, date, report)
	}
	if err != nil && r.ctx.Err() == nil {
		err = r.outOfSpace(dir, size-sent.Load(), err)
	}
	if err != nil && !r.uploadsResume() {
		r.abandon(tmp)
	}
	return tmp, err
}

// abandonResumePartials marks the resumable partials of this file version
// for deletion once uploads to the server no longer resume.
func (r *run) abandonResumePartials(dir, rel string, size int64, date time.Time) {
	version := fmt.Sprintf("%d:%d", size, date.UnixNano())
	for _, kind := range append([]string{uploadPartialKind}, olderUploadPartialKinds...) {
		p := path.Join(dir, r.resumeName(kind, rel, version))
		if entry, err := r.c.Stat(r.ctx, p); err == nil && !entry.IsDir {
			r.touchPartial(path.Base(p))
			r.abandon(p)
		}
	}
}

// uploadPartialKind names the current partial format: holes are possible
// only in the last 16 MiB. Older executables resume closer to the end, so a
// partial gets a new identity whenever that distance grows, and an older
// executable cannot publish one with an unfinished window.
const uploadPartialKind = "upload-window16m-v3"

// olderUploadPartialKinds have their holes inside the current window, newest first.
var olderUploadPartialKinds = []string{"upload-window2m-v2", "upload-window512k-v1", "upload"}

func (r *run) uploadPartialPath(dir, rel string, size int64, date time.Time) (string, error) {
	version := fmt.Sprintf("%d:%d", size, date.UnixNano())
	tmp := path.Join(dir, r.touchPartial(r.resumeName(uploadPartialKind, rel, version)))
	if size < sshfs.PipelineThreshold {
		// A small file is sent again sooner than an old partial is looked up.
		return tmp, nil
	}
	// A partial of an older format has its holes inside the current window.
	for _, kind := range olderUploadPartialKinds {
		oldName := r.resumeName(kind, rel, version)
		old := path.Join(dir, oldName)
		entry, err := r.c.Stat(r.ctx, old)
		if errors.Is(err, remote.ErrNotFound) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("could not inspect the previous upload partial: %w", err)
		}
		// Both can exist if an older executable ran after the upgrade.
		if _, err := r.c.Stat(r.ctx, tmp); err == nil {
			return tmp, nil
		} else if !errors.Is(err, remote.ErrNotFound) {
			return "", err
		}
		if entry.IsDir || entry.Unsupported || entry.Size > size {
			return "", errors.New("the previous upload partial has an unexpected type or size")
		}
		r.touchPartial(oldName)
		if err := r.c.MoveNew(r.ctx, old, tmp); err != nil {
			return "", fmt.Errorf("could not adopt the previous upload partial: %w", err)
		}
		return tmp, nil
	}
	return tmp, nil
}

// freshPartial is the partial that replaced one the server would not reopen.
func (r *run) freshPartial(rel string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fresh[rel]
}

func (r *run) newFreshPartial(rel string) string {
	b := make([]byte, 16)
	rand.Read(b)
	name := r.touchPartial(r.resumeOwner + hex.EncodeToString(b))
	r.mu.Lock()
	r.fresh[rel] = name
	r.mu.Unlock()
	return name
}
