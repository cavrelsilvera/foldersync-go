package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/fsx"
	"foldersync/internal/remote"
)

// Choices for an edit that changes a folder location of a pair.
const (
	ChangeMove            = "move"   // move the content to the new location, keep the sync state
	ChangeRescan          = "rescan" // leave both locations alone, compare the new pairing from scratch
	ChangeKeepWebDAVDates = "keep-webdav-dates"
)

// ChangePreview tells the user what an edit of a pair's folders involves,
// before anything happens.
type ChangePreview struct {
	ConnectionChanged  bool   `json:"connectionChanged"`
	ProtocolChanged    bool   `json:"protocolChanged"`
	LocalChanged       bool   `json:"localChanged"`
	RemoteChanged      bool   `json:"remoteChanged"`
	OldLocal           string `json:"oldLocal"`
	NewLocal           string `json:"newLocal"`
	OldRemote          string `json:"oldRemote"`
	NewRemote          string `json:"newRemote"`
	Tracked            int    `json:"tracked"` // files with sync state
	CanMove            bool   `json:"canMove"` // the move option is available
	CanKeepWebDAVDates bool   `json:"-"`
	MoveBlocked        string `json:"moveBlocked"` // why not
	MoveHow            string `json:"moveHow"`     // what a move does, in words
	RescanEffect       string `json:"rescanEffect"`
	Running            bool   `json:"running"` // a sync of this pair runs now and will be interrupted
}

func within(child, parent string) bool {
	c, p := filepath.Clean(child), filepath.Clean(parent)
	if runtime.GOOS == "windows" {
		c, p = strings.ToLower(c), strings.ToLower(p)
	}
	return c == p || strings.HasPrefix(c, strings.TrimRight(p, string(filepath.Separator))+string(filepath.Separator))
}

func nearestExisting(p string) string {
	for {
		if _, err := os.Stat(p); err == nil {
			return p
		}
		next := filepath.Dir(p)
		if next == p {
			return p
		}
		p = next
	}
}

// checkLocalMove returns "" when the local folder can move, or the reason it cannot.
func checkLocalMove(oldDir, newDir string) (blocked string, sameVolume bool) {
	if fi, err := os.Stat(oldDir); err != nil || !fi.IsDir() {
		return "the current folder " + oldDir + " is not available", false
	}
	if within(newDir, oldDir) || within(oldDir, newDir) {
		return "one folder lies inside the other", false
	}
	if fi, err := os.Stat(newDir); err == nil {
		if !fi.IsDir() {
			return newDir + " exists and is a file", false
		}
		if ents, err := os.ReadDir(newDir); err != nil || len(ents) > 0 {
			return "the new folder already holds files. A move needs a new or an empty folder, so nothing gets overwritten", false
		}
	}
	a, b := fsx.Volume(oldDir), fsx.Volume(nearestExisting(newDir))
	return "", a != "" && a == b
}

// checkRemoteMove returns "" when the remote folder can move, or the reason it cannot.
func checkRemoteMove(ctx context.Context, c remote.Client, oldDir, newDir string) string {
	o, n := path.Clean(oldDir), path.Clean(newDir)
	if o == n || strings.HasPrefix(n, o+"/") || strings.HasPrefix(o, n+"/") {
		return "one remote folder lies inside the other"
	}
	if e, err := c.Stat(ctx, o); err != nil || !e.IsDir {
		return "the current remote folder " + o + " is not available"
	}
	e, err := c.Stat(ctx, n)
	switch {
	case errors.Is(err, remote.ErrNotFound):
		return ""
	case err != nil:
		return "cannot check the new remote folder: " + err.Error()
	case !e.IsDir:
		return n + " exists on the server and is a file"
	}
	if ents, err := c.List(ctx, n); err != nil || len(ents) > 0 {
		return "the new remote folder already holds files. A move needs a new or an empty folder, so nothing gets overwritten"
	}
	return ""
}

// PreviewChange describes what saving an edited pair would involve. It
// changes nothing.
func (a *App) PreviewChange(ctx context.Context, p config.Pair) (ChangePreview, error) {
	if err := p.Normalize(); err != nil {
		return ChangePreview{}, err
	}
	old, ok := a.findPair(p.ID)
	if !ok {
		return ChangePreview{}, nil
	}
	pv := ChangePreview{ConnectionChanged: old.ConnectionID != p.ConnectionID, ProtocolChanged: old.Protocol() != p.Protocol(), LocalChanged: old.Local != p.Local, RemoteChanged: old.Remote != p.Remote,
		OldLocal: old.Local, NewLocal: p.Local, OldRemote: old.Remote, NewRemote: p.Remote}
	pv.CanKeepWebDAVDates = canKeepWebDAVDates(old, p)
	if !pv.LocalChanged && !pv.RemoteChanged && !pv.ProtocolChanged && !pv.ConnectionChanged {
		return pv, nil
	}
	state, err := a.db.Load(p.ID)
	if err != nil {
		return pv, err
	}
	for _, r := range state {
		if !r.Dir {
			pv.Tracked++
		}
	}
	a.mu.Lock()
	pv.Running = a.runningID == p.ID
	a.mu.Unlock()

	pv.RescanEffect = "Nothing moves and nothing is deleted. The old location keeps its files and is no longer synced. The new pairing is compared file by file: a file that exists on one side only is copied to the other side, and files that exist on both sides are compared by content."
	if p.Direction != config.DirTwoWay && p.OneWayMode == config.ModeMirror {
		pv.RescanEffect = "Nothing moves. The old location keeps its files and is no longer synced. This pair is a mirror: files on the destination that the source does not have go to trash. The safety stop asks first when that covers more than half of the destination."
	}
	switch {
	case pv.ProtocolChanged || pv.ConnectionChanged:
		pv.MoveBlocked = "the connection changed; compare the folders from scratch"
	case pv.LocalChanged && pv.RemoteChanged:
		pv.MoveBlocked = "both locations changed. Change one location at a time to use a move"
	case pv.LocalChanged:
		blocked, same := checkLocalMove(old.Local, p.Local)
		pv.MoveBlocked = blocked
		if same {
			pv.MoveHow = fmt.Sprintf("Renames the folder %s to %s on the same drive. This takes a moment and copies nothing.", old.Local, p.Local)
		} else {
			pv.MoveHow = fmt.Sprintf("Copies the folder %s to %s on another drive, checks every copied file against the original, and only then removes the original.", old.Local, p.Local)
		}
	default:
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		c, err := a.client(cctx, a.cfg.Get(), old.Protocol(), old.ConnectionID)
		if err != nil {
			pv.MoveBlocked = err.Error()
			break
		}
		defer c.Close()
		pv.MoveBlocked = checkRemoteMove(cctx, c, old.Remote, p.Remote)
		pv.MoveHow = fmt.Sprintf("Asks the server to rename the folder %s to %s. The files stay on the server and nothing transfers. Other machines that sync with %s stop with a message until you point them at the new folder.", old.Remote, p.Remote, old.Remote)
	}
	pv.CanMove = pv.MoveBlocked == ""
	if pv.CanMove {
		pv.MoveHow += fmt.Sprintf(" The %d synced files keep their sync state, so nothing uploads or downloads again.", pv.Tracked)
	}
	return pv, nil
}

// movePair moves the content of one side to its new location and keeps the
// sync state. The pair does not sync while this runs.
func (a *App) movePair(ctx context.Context, old, p config.Pair) error {
	localChanged, remoteChanged := old.Local != p.Local, old.Remote != p.Remote
	if localChanged && remoteChanged {
		return errors.New("both locations changed. Change one location at a time to use a move")
	}
	release := a.freeze(p.ID)
	defer release()
	logf := func(level, f string, args ...any) { a.Log(p.Name, level, fmt.Sprintf(f, args...)) }

	if localChanged {
		if blocked, _ := checkLocalMove(old.Local, p.Local); blocked != "" {
			return errors.New("cannot move: " + blocked)
		}
		logf("info", "moving %s to %s", old.Local, p.Local)
		copied, err := moveLocalTree(ctx, old.Local, p.Local, logf)
		if err != nil {
			return fmt.Errorf("the move did not happen, and the original folder is untouched: %w", err)
		}
		if err := a.storePair(p); err != nil {
			return err
		}
		if copied {
			a.refreshLocalState(p)
		}
		logf("info", "moved the local folder to %s; the sync state is kept", p.Local)
		return nil
	}

	c, err := a.client(ctx, a.cfg.Get(), old.Protocol(), old.ConnectionID)
	if err != nil {
		return err
	}
	defer c.Close()
	if blocked := checkRemoteMove(ctx, c, old.Remote, p.Remote); blocked != "" {
		return errors.New("cannot move: " + blocked)
	}
	before, err := scanRemote(ctx, c, old.Remote, nil)
	if err != nil {
		return err
	}
	if _, err := c.Stat(ctx, p.Remote); err == nil {
		// Present and empty (checked above): make room for the rename.
		if err := c.Delete(ctx, p.Remote); err != nil {
			return err
		}
	}
	if err := c.MkcolAll(ctx, path.Dir(path.Clean(p.Remote))); err != nil {
		return err
	}
	logf("info", "asking the server to move %s to %s", old.Remote, p.Remote)
	if err := c.MoveNew(ctx, old.Remote, p.Remote); err != nil {
		return fmt.Errorf("the server did not move the folder, and it is untouched: %w", err)
	}
	if err := a.storePair(p); err != nil {
		return err
	}
	// The server may label moved files with new version tags. Files whose size
	// and time are the same as before the move are the same files, so their
	// sync state follows the new tag instead of forcing a download.
	if after, err := scanRemote(ctx, c, p.Remote, nil); err == nil {
		state, _ := a.db.Load(p.ID)
		for rel, rec := range state {
			b, okB := before.items[rel]
			n, okN := after.items[rel]
			if !rec.Dir && okB && okN && rec.RVer == b.Ver && n.Ver != b.Ver && n.Size == b.Size && n.Mtime.Equal(b.Mtime) {
				rec.RVer = n.Ver
				a.db.Put(p.ID, rel, rec)
			}
		}
	}
	logf("info", "moved the remote folder to %s; the sync state is kept", p.Remote)
	return nil
}

// refreshLocalState re-reads file times after a copy to another drive, where
// time stamps can be stored with another precision. The content was verified,
// so only the recorded time changes.
func (a *App) refreshLocalState(p config.Pair) {
	state, err := a.db.Load(p.ID)
	if err != nil {
		return
	}
	for rel, rec := range state {
		if rec.Dir {
			continue
		}
		fi, err := os.Stat(filepath.Join(p.Local, filepath.FromSlash(rel)))
		if err == nil && fi.Size() == rec.LSize && fi.ModTime().UnixNano() != rec.LMtime {
			rec.LMtime = fi.ModTime().UnixNano()
			a.db.Put(p.ID, rel, rec)
		}
	}
}

func fileHash(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

// renameTree and forceCopy are variables so a test can force the copy path.
var (
	renameTree = os.Rename
	forceCopy  = false
)

// moveLocalTree moves a folder. On one drive it renames. Across drives it
// copies, verifies every file, and removes the original last. On any error
// before that last step the original is untouched and the partial copy is
// removed. copied reports which of the two happened.
func moveLocalTree(ctx context.Context, oldDir, newDir string, logf func(level, f string, args ...any)) (copied bool, err error) {
	if err := os.MkdirAll(filepath.Dir(newDir), 0o755); err != nil {
		return false, err
	}
	if _, err := os.Stat(newDir); err == nil {
		if err := os.Remove(newDir); err != nil { // only succeeds on an empty folder
			return false, err
		}
	}
	sameDrive := fsx.Volume(oldDir) != "" && fsx.Volume(oldDir) == fsx.Volume(filepath.Dir(newDir))
	if err := renameTree(oldDir, newDir); err == nil {
		return false, nil
	} else if sameDrive && !forceCopy {
		// On one drive a rename is the only sound way; a failure usually means
		// another program holds a file in the folder open.
		return false, fmt.Errorf("cannot rename the folder (is a file in it open in another program?): %w", err)
	}

	// Another drive: copy, verify, then remove.
	type item struct {
		rel  string
		info fs.FileInfo
	}
	var files []item
	undo := func() { os.RemoveAll(newDir) }
	err = filepath.WalkDir(oldDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, _ := filepath.Rel(oldDir, p)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.MkdirAll(filepath.Join(newDir, rel), 0o755)
		case info.Mode().IsRegular():
			files = append(files, item{rel, info})
			return nil
		}
		return fmt.Errorf("%s is a link or a special file. A move to another drive cannot carry it; move the folder yourself, or choose re-scan", p)
	})
	if err != nil {
		undo()
		return false, err
	}
	for i, f := range files {
		if err := ctx.Err(); err != nil {
			undo()
			return false, err
		}
		src, dst := filepath.Join(oldDir, f.rel), filepath.Join(newDir, f.rel)
		if err := copyFile(src, dst); err != nil {
			undo()
			return false, err
		}
		os.Chmod(dst, f.info.Mode().Perm())
		if (i+1)%500 == 0 {
			logf("info", "copied %d of %d files", i+1, len(files))
		}
	}
	for i, f := range files {
		if err := ctx.Err(); err != nil {
			undo()
			return false, err
		}
		src, dst := filepath.Join(oldDir, f.rel), filepath.Join(newDir, f.rel)
		cur, err := os.Stat(src)
		if err != nil || cur.Size() != f.info.Size() || !cur.ModTime().Equal(f.info.ModTime()) {
			undo()
			return false, fmt.Errorf("%s changed during the move", src)
		}
		a, errA := fileHash(src)
		b, errB := fileHash(dst)
		if errA != nil || errB != nil || !bytes.Equal(a, b) {
			undo()
			return false, fmt.Errorf("the copy of %s does not match the original", src)
		}
		if (i+1)%500 == 0 {
			logf("info", "verified %d of %d files", i+1, len(files))
		}
	}
	// Every file is verified at the new place. Only now the original goes.
	if err := os.RemoveAll(oldDir); err != nil {
		logf("warn", "the content is complete at %s, but the old folder %s could not be removed fully: %v. Remove it by hand", newDir, oldDir, err)
	}
	return true, nil
}
