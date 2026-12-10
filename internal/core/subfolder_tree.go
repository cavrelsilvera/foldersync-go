package core

import (
	"context"
	"io/fs"
	"os"
	"path"
	"path/filepath"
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
		out = append(out, folderRow(p, filter, name, crel, link))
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

func folderRow(p config.Pair, filter *config.Filter, name, rel string, link bool) Subfolder {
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
