package core

import (
	"fmt"
	"path"
	"sort"

	"foldersync/internal/config"
	"foldersync/internal/remote"
	"foldersync/internal/store"
)

// A local rename of a delivered file shows up as a new local file with no
// record and a recorded file whose local copy is gone. When the new file has
// exactly the size and modified time recorded for the old one, and the
// server copy is still the one the record describes, the run renames the
// server copy instead of uploading the file again and deleting the old copy.
// An archiver that renames its first volume once it is done, or a person who
// renames a large delivered file, then costs one server rename.
//
// Only rules that already carry a local delete to the server rename there:
// mirror and two-way. Copy keeps destination files, and upload-once leaves
// the server side to whoever collects the files, so both upload as before.

// renameKey is what a renamed file keeps: its size and modified time.
type renameKey struct{ size, mtime int64 }

func (r *run) followsRenames() bool {
	return r.pair.Direction == config.DirTwoWay ||
		(r.pair.Direction == config.DirUpload && r.pair.OneWayMode == config.ModeMirror)
}

// renamePairs maps each new local path to the recorded path it was renamed
// from. A size and time that more than one new or old file shares is left
// out, because the match would be a guess.
func (r *run) renamePairs(local map[string]litem, server map[string]ritem, state map[string]store.Rec, skip func(string) bool) map[string]string {
	if !r.followsRenames() {
		return nil
	}
	news := map[renameKey][]string{}
	for rel, l := range local {
		if l.IsDir || skip(rel) {
			continue
		}
		if _, recorded := state[rel]; recorded {
			continue
		}
		if _, onServer := server[rel]; onServer {
			continue
		}
		k := renameKey{l.Size, l.Mtime}
		news[k] = append(news[k], rel)
	}
	if len(news) == 0 {
		return nil
	}
	olds := map[renameKey][]string{}
	for rel, s := range state {
		if s.Dir || skip(rel) {
			continue
		}
		if _, still := local[rel]; still {
			continue
		}
		k := renameKey{s.LSize, s.LMtime}
		if len(news[k]) == 0 {
			continue
		}
		ri, ok := server[rel]
		if !ok || ri.IsDir || ri.Ver != remote.NormVersion(s.RVer) {
			continue // the server copy is gone or no longer the delivered one
		}
		olds[k] = append(olds[k], rel)
	}
	pairs := map[string]string{}
	for k, from := range olds {
		if to := news[k]; len(from) == 1 && len(to) == 1 {
			pairs[to[0]] = from[0]
		}
	}
	return pairs
}

// localRenames plans the server renames for this run, in path order.
func (r *run) localRenames(paths []string, local map[string]litem, server map[string]ritem, state map[string]store.Rec) []fileAction {
	inRun := make(map[string]bool, len(paths))
	for _, p := range paths {
		inRun[p] = true
	}
	pairs := r.renamePairs(local, server, state, func(rel string) bool { return !inRun[rel] })
	var out []fileAction
	for to, from := range pairs {
		l, ri, s := local[to], server[from], state[from]
		out = append(out, fileAction{rel: to, k: kRename, l: &l, r: &ri, s: &s, from: from})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].rel < out[j].rel })
	return out
}

// renameRemote renames the server copy of a.from to a.rel. If the server
// refuses, the file uploads under its new name instead, and the old copy is
// handled like any other local delete on a later run.
func (r *run) renameRemote(a fileAction) error {
	if _, err := r.checkLocal(a.rel, a.l); err != nil {
		return err
	}
	if _, err := r.checkLocal(a.from, nil); err != nil {
		return err
	}
	if err := r.checkRemote(a.from, a.r); err != nil {
		return err
	}
	if err := r.checkRemote(a.rel, nil); err != nil {
		return err
	}
	from, to := r.rpath(a.from), r.rpath(a.rel)
	if err := r.ensureRemoteDir(path.Dir(to)); err != nil {
		return fmt.Errorf("could not access the remote folder %q: %w", path.Dir(to), err)
	}
	if err := r.c.MoveNew(r.ctx, from, to); err != nil {
		if r.ctx.Err() != nil {
			return err
		}
		r.info("the server did not rename %s to %s (%v), so %s uploads under its new name", a.from, a.rel, err, a.rel)
		return r.upload(a.rel, nil)
	}
	st, err := r.c.Stat(r.ctx, to)
	if err != nil {
		return err
	}
	if err := r.db.Put(r.pair.ID, a.rel, store.Rec{LSize: a.l.Size, LMtime: a.l.Mtime, RVer: st.Version()}); err != nil {
		return err
	}
	if err := r.db.Delete(r.pair.ID, a.from); err != nil {
		return err
	}
	r.mu.Lock()
	r.sum.Renamed++
	r.mu.Unlock()
	r.info("renamed %s to %s on the server to match this machine; nothing was uploaded again", a.from, a.rel)
	return nil
}
