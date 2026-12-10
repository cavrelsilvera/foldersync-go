package core

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"time"
)

// stampLayout names the run folders under .fsync-trash.
const stampLayout = "20060102-150405"

// expiredStamp reports whether a trash folder name is one of FolderSync's
// own run stamps and older than the cutoff. Any other name is left alone.
func expiredStamp(name string, cutoff time.Time) bool {
	if len(name) != len(stampLayout) {
		return false
	}
	t, err := time.ParseInLocation(stampLayout, name, time.Local)
	return err == nil && t.Before(cutoff)
}

// emptyTrash removes run folders older than the pair's trash days from
// .fsync-trash on both sides. Nothing else under .fsync-trash is touched.
func (r *run) emptyTrash() {
	days := r.pair.TrashDays
	if days <= 0 || r.ctx.Err() != nil {
		return
	}
	cutoff := time.Now().AddDate(0, 0, -days)
	r.emptyLocalTrash(cutoff)
	if r.ctx.Err() == nil && r.lost == nil {
		r.emptyRemoteTrash(cutoff)
	}
}

func (r *run) emptyLocalTrash(cutoff time.Time) {
	root := filepath.Join(r.pair.Local, trashDir)
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || e.Type()&fs.ModeSymlink != 0 || e.Name() == r.stamp || !expiredStamp(e.Name(), cutoff) {
			continue
		}
		dir := filepath.Join(root, e.Name())
		size := localTreeSize(dir)
		if err := os.RemoveAll(dir); err != nil {
			r.warn("could not empty trash folder %s on this computer: %v", e.Name(), err)
			continue
		}
		r.info("emptied trash folder %s on this computer (%s, older than %d days)", e.Name(), FormatSize(size), r.pair.TrashDays)
	}
}

func localTreeSize(dir string) int64 {
	var size int64
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				size += fi.Size()
			}
		}
		return nil
	})
	return size
}

func (r *run) emptyRemoteTrash(cutoff time.Time) {
	root := path.Join(r.pair.Remote, trashDir)
	entries, err := r.c.List(r.ctx, root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir || e.Name == r.stamp || !expiredStamp(e.Name, cutoff) {
			continue
		}
		dir := path.Join(root, e.Name)
		size, err := r.removeRemoteTree(dir)
		if err != nil {
			r.warn("could not empty trash folder %s on the server: %v", e.Name, err)
			continue
		}
		r.info("emptied trash folder %s on the server (%s, older than %d days)", e.Name, FormatSize(size), r.pair.TrashDays)
	}
}

// removeRemoteTree deletes a server folder's files, then its folders,
// deepest first, so it works where a folder must be empty to go.
func (r *run) removeRemoteTree(dir string) (int64, error) {
	entries, err := r.c.List(r.ctx, dir)
	if err != nil {
		return 0, err
	}
	var size int64
	for _, e := range entries {
		if err := r.ctx.Err(); err != nil {
			return size, err
		}
		p := path.Join(dir, e.Name)
		if e.IsDir {
			n, err := r.removeRemoteTree(p)
			size += n
			if err != nil {
				return size, err
			}
			continue
		}
		if err := r.c.Delete(r.ctx, p); err != nil {
			return size, err
		}
		size += e.Size
	}
	return size, r.c.Delete(r.ctx, dir)
}

// LocalTrashSize adds up the files in a pair's local .fsync-trash.
func LocalTrashSize(local string) int64 {
	return localTreeSize(filepath.Join(local, trashDir))
}
