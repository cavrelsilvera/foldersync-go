package core

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"foldersync/internal/config"
)

// FolderState is how a folder takes part in a pair's sync, for the folder
// tree in the pair editor.
type FolderState string

const (
	FolderIncluded      FolderState = "included"
	FolderExcluded      FolderState = "excluded"      // in the pair's excluded folders, or inside one
	FolderPartial       FolderState = "partial"       // a folder below it is excluded
	FolderByPattern     FolderState = "byPattern"     // an Ignore line or the temporary-files list leaves it out
	FolderAlwaysSkipped FolderState = "alwaysSkipped" // @eaDir, $RECYCLE.BIN and the like
)

// Subfolder is one row of the folder tree.
type Subfolder struct {
	Name  string      `json:"name"`
	Rel   string      `json:"rel"` // from the pair folder, with /
	State FolderState `json:"state"`
	// Inherited: excluded because a folder above it is; it cannot be ticked
	// on its own.
	Inherited bool `json:"inherited,omitempty"`
	// Pattern is the Ignore line or temporary-files pattern for byPattern.
	Pattern string `json:"pattern,omitempty"`
	// Link: a symbolic link or junction; it syncs only with Follow links on.
	Link bool `json:"link,omitempty"`
}

// ListSubfolders returns the folders directly inside rel ("" is the pair
// folder) on this computer, sorted by name, each with its state. It reads
// one level only, so the tree loads as it is opened.
func ListSubfolders(p config.Pair, rel string) ([]Subfolder, error) {
	if rel != "" {
		clean, err := config.CleanFolder(rel)
		if err != nil {
			return nil, err
		}
		rel = clean
	}
	filter, err := config.PairFilter(withoutFolders(p))
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(p.Local, filepath.FromSlash(rel)))
	if err != nil {
		return nil, err
	}
	var out []Subfolder
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, internalPrefix) {
			continue // FolderSync's own trash and temporary files
		}
		dir, link := e.IsDir(), e.Type()&fs.ModeSymlink != 0
		if !dir && (link || e.Type()&fs.ModeIrregular != 0) {
			fi, err := os.Stat(filepath.Join(p.Local, filepath.FromSlash(rel), name))
			dir, link = err == nil && fi.IsDir(), true
		}
		if !dir {
			continue
		}
		crel := name
		if rel != "" {
			crel = rel + "/" + name
		}
		out = append(out, folderState(p, filter, name, crel, link))
	}
	slices.SortFunc(out, func(a, b Subfolder) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out, nil
}

// withoutFolders is the pair's filter without its excluded folders, so a
// pattern match can be told apart from an excluded folder.
func withoutFolders(p config.Pair) config.Pair {
	p.ExcludeFolders = nil
	return p
}

func folderState(p config.Pair, filter *config.Filter, name, rel string, link bool) Subfolder {
	row := Subfolder{Name: name, Rel: rel, State: FolderIncluded, Link: link}
	switch {
	case ignored(name):
		row.State = FolderAlwaysSkipped
	case config.ExcludedAbove(p.ExcludeFolders, rel) != "":
		row.State, row.Inherited = FolderExcluded, true
	case config.FolderExcluded(p.ExcludeFolders, rel):
		row.State = FolderExcluded
	case filter.TopOnly():
		row.State, row.Pattern = FolderByPattern, "Include subfolders is off"
	case filter.Ignored(rel):
		row.State = FolderByPattern
		for q := rel; q != "." && q != ""; q = path.Dir(q) {
			if row.Pattern = filter.IgnoredBy(q); row.Pattern != "" {
				break
			}
		}
	case config.FolderHasExcluded(p.ExcludeFolders, rel):
		row.State = FolderPartial
	}
	return row
}

// FolderSize adds up the files below a local folder of the pair. It reports
// the running total to progress as it goes and stops when ctx is canceled,
// returning what it counted so far with the context's error.
func FolderSize(ctx context.Context, p config.Pair, rel string, progress func(bytes int64, files int)) (int64, int, error) {
	root := p.Local
	if rel != "" {
		clean, err := config.CleanFolder(rel)
		if err != nil {
			return 0, 0, err
		}
		root = filepath.Join(p.Local, filepath.FromSlash(clean))
	}
	var size int64
	files := 0
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if err != nil {
			return nil // an unreadable folder counts as empty
		}
		if d.IsDir() && strings.HasPrefix(d.Name(), internalPrefix) {
			return filepath.SkipDir
		}
		if d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				size += fi.Size()
				files++
				if progress != nil && files%500 == 0 {
					progress(size, files)
				}
			}
		}
		return nil
	})
	if progress != nil {
		progress(size, files)
	}
	return size, files, err
}

// RowStates works out the state of known folder rows again for the pair as
// it is now edited, without reading the disk. The rows' Name, Rel and Link
// are kept.
func RowStates(p config.Pair, rows []Subfolder) ([]Subfolder, error) {
	filter, err := config.PairFilter(withoutFolders(p))
	if err != nil {
		return rows, err
	}
	out := make([]Subfolder, len(rows))
	for i, row := range rows {
		out[i] = folderState(p, filter, row.Name, row.Rel, row.Link)
	}
	return out, nil
}

// WhyLeftOut explains in a few words why a file at rel (from the pair
// folder, with /) stays out of the sync, or returns "" when it syncs.
func WhyLeftOut(p config.Pair, rel string) (string, error) {
	rel = strings.Trim(strings.ReplaceAll(strings.TrimSpace(rel), `\`, "/"), "/")
	if rel == "" {
		return "", nil
	}
	filter, err := config.PairFilter(withoutFolders(p))
	if err != nil {
		return "", err
	}
	parts := strings.Split(rel, "/")
	for i, name := range parts {
		if strings.HasPrefix(name, internalPrefix) {
			return "FolderSync's own file", nil
		}
		if ignored(name) {
			return "always skipped (" + name + ")", nil
		}
		if i < len(parts)-1 {
			folder := strings.Join(parts[:i+1], "/")
			if config.FolderExcluded(p.ExcludeFolders, folder) {
				return "folder '" + folder + "' is unticked", nil
			}
		}
	}
	if filter.TopOnly() && len(parts) > 1 {
		return "Include subfolders is off", nil
	}
	for i := len(parts); i > 0; i-- {
		q := strings.Join(parts[:i], "/")
		if filter.System(q) {
			return "temporary file", nil
		}
		if line := filter.IgnoredBy(q); line != "" {
			return "matches Ignore pattern " + line, nil
		}
	}
	if p.SkipRootFiles && len(parts) == 1 {
		return "Include files in the top folder is off", nil
	}
	if !filter.Included(rel) {
		return "not in Only include", nil
	}
	return "", nil
}

// TreeSides reports which sides the folder tree lists for a pair: the side
// files come from, and also the other side when the sync can change or
// delete folders there (two-way, and mirror either way), so every folder
// the sync would touch can be unticked.
func TreeSides(p config.Pair) (local, server bool) {
	switch {
	case p.Direction == config.DirUpload && p.OneWayMode != config.ModeMirror:
		return true, false
	case p.Direction == config.DirDownload && p.OneWayMode != config.ModeMirror:
		return false, true
	}
	return true, true
}

// ListPairSubfolders lists one level of the folder tree for the pair as
// edited: the sides TreeSides names, merged by name. A side whose folder is
// not filled in yet is left out. A local folder that does not exist yet is
// empty; a server that cannot be read is an error, so the tree never hides
// the folders the sync would bring in.
func (a *App) ListPairSubfolders(ctx context.Context, p config.Pair, rel string) ([]Subfolder, error) {
	local, server := TreeSides(p)
	local = local && strings.TrimSpace(p.Local) != ""
	server = server && strings.TrimSpace(p.Remote) != ""
	if !local && !server {
		return nil, errors.New("choose the folder first")
	}
	var mine, theirs []Subfolder
	if local {
		rows, err := ListSubfolders(p, rel)
		if err != nil && !(server && errors.Is(err, fs.ErrNotExist)) {
			return nil, err
		}
		mine = rows
	}
	if server {
		rows, err := a.ListRemoteSubfolders(ctx, p, rel)
		if err != nil {
			return nil, err
		}
		theirs = rows
	}
	return mergeSubfolders(mine, theirs), nil
}

// mergeSubfolders joins the two sides' rows, one row per folder, sorted by
// name. A folder on both sides keeps the local row, which knows about links.
func mergeSubfolders(local, server []Subfolder) []Subfolder {
	out := slices.Clone(local)
	for _, row := range server {
		if !slices.ContainsFunc(local, func(l Subfolder) bool { return sameFolderName(l.Name, row.Name) }) {
			out = append(out, row)
		}
	}
	slices.SortFunc(out, func(a, b Subfolder) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out
}

// sameFolderName follows the excluded-folder matching: letter case counts
// except on Windows.
func sameFolderName(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// ListRemoteSubfolders is ListSubfolders for the server side.
func (a *App) ListRemoteSubfolders(ctx context.Context, p config.Pair, rel string) ([]Subfolder, error) {
	if rel != "" {
		clean, err := config.CleanFolder(rel)
		if err != nil {
			return nil, err
		}
		rel = clean
	}
	filter, err := config.PairFilter(withoutFolders(p))
	if err != nil {
		return nil, err
	}
	listing, err := a.BrowseRemoteConnection(ctx, path.Join("/", p.Remote, rel), p.Protocol(), p.ConnectionID)
	if err != nil {
		return nil, err
	}
	var out []Subfolder
	for _, dir := range listing.Dirs {
		name := path.Base(dir)
		if strings.HasPrefix(name, internalPrefix) {
			continue
		}
		crel := name
		if rel != "" {
			crel = rel + "/" + name
		}
		out = append(out, folderState(p, filter, name, crel, false))
	}
	slices.SortFunc(out, func(a, b Subfolder) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out, nil
}
