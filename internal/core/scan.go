package core

import (
	"context"
	"fmt"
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

// Names with this prefix belong to the app (trash and temp files) and never sync.
const internalPrefix = ".fsync-"

const trashDir = ".fsync-trash"

// ignoredNames are files and folders that the server or an operating system keeps
// for itself. They never sync in either direction and are never deleted.
// Keys are lower case.
var ignoredNames = map[string]bool{
	"#recycle":                  true, // Synology recycle bin of a shared folder
	"#snapshot":                 true, // Synology snapshot browser
	"@eadir":                    true, // Synology index and thumbnail data
	"@tmp":                      true, // Synology temp folder
	".ds_store":                 true, // macOS Finder
	".appledouble":              true,
	"thumbs.db":                 true, // Windows thumbnail cache
	"desktop.ini":               true, // Windows folder view settings
	"$recycle.bin":              true, // Windows recycle bin of a drive
	"system volume information": true, // Windows restore points and indexing
}

// partialSuffixes mark downloads a browser is still writing.
var partialSuffixes = []string{".crdownload", ".part", ".partial"}

// ignored reports whether a name stays out of the sync. Besides system names
// this covers files that only exist while another program writes: Office
// owner files (~$Report.docx), Office save temp files (~WRL0001.tmp) and
// browser partial downloads.
func ignored(name string) bool {
	lower := strings.ToLower(name)
	if ignoredNames[lower] || strings.HasPrefix(name, "._") || strings.HasPrefix(name, "~$") ||
		(strings.HasPrefix(name, "~") && strings.HasSuffix(lower, ".tmp")) {
		return true
	}
	for _, suffix := range partialSuffixes {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

// IsIgnoredSyncName reports whether a file or folder name is excluded from sync.
func IsIgnoredSyncName(name string) bool {
	return strings.HasPrefix(name, internalPrefix) || ignored(name)
}

// IgnoredNames lists the names that never sync, for the settings page.
func IgnoredNames() []string {
	return []string{"#recycle", "#snapshot", "@eaDir", "@tmp", ".DS_Store", ".AppleDouble", "._*", "Thumbs.db", "desktop.ini", "$RECYCLE.BIN", "System Volume Information", "~$*", "~*.tmp", "*.crdownload", "*.part", "*.partial", ".fsync-*"}
}

// SafeRemoteName reports whether a name from a server listing can become one
// local file or folder name. The server controls these names. A name with a
// path separator or a parent reference would put a download outside the sync
// folder, so it never reaches the local disk. On Windows, filepath.IsLocal also
// rejects drive letters and alternate data streams (any colon). Device names
// such as CON, nul.txt and COM1 are rejected on every platform, because older
// Windows opens the device for them and the folder may later sync to Windows.
func SafeRemoteName(name string) bool {
	return name != "" && name != "." && name != ".." &&
		!strings.ContainsAny(name, "/\\\x00") && !windowsDeviceName(name) &&
		filepath.IsLocal(name)
}

// windowsDeviceName reports whether name is a reserved Windows device name,
// with or without an extension.
func windowsDeviceName(name string) bool {
	base, _, _ := strings.Cut(name, ".")
	base = strings.ToUpper(strings.TrimRight(base, " "))
	switch base {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	if len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) {
		return base[3] >= '1' && base[3] <= '9'
	}
	if strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT") {
		switch base[3:] {
		case "¹", "²", "³":
			return true
		}
	}
	return false
}

type litem struct {
	IsDir bool
	Size  int64
	Mtime int64 // unix nanoseconds
}

type ritem struct {
	IsDir        bool
	Size         int64
	Mtime        time.Time
	Ver          string
	HasSavedDate bool
}

type localScan struct {
	items           map[string]litem
	blocked         []string // paths the scan could not see into; the sync leaves them alone
	warnings        []string
	linkDirs        []string // folders reached through a link (relative paths)
	expiredPartials []string
	systemSkipped   []string // left out by Skip temporary files
}

func isLink(lfi, fi os.FileInfo) bool {
	if lfi.Mode()&os.ModeSymlink != 0 {
		return true
	}
	// Windows reports a junction as an irregular entry that resolves to a folder.
	return runtime.GOOS == "windows" && lfi.Mode()&os.ModeIrregular != 0 && fi != nil && fi.IsDir()
}

// scanLocal walks a folder. With follow set it walks into linked folders and
// reads linked files as regular content. A read error stops the scan, because
// a folder that cannot be read must never look like a folder that was emptied.
func scanLocal(ctx context.Context, root string, follow bool, filter *config.Filter) (*localScan, error) {
	rfi, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("local folder %s is not available: %w", root, err)
	}
	if !rfi.IsDir() {
		return nil, fmt.Errorf("local path %s is not a folder", root)
	}
	sc := &localScan{items: map[string]litem{}}
	seen := map[string]string{}
	if id := fsx.ID(root, rfi); id != "" {
		seen[id] = "(the sync folder itself)"
	}
	var walk func(abs, rel string) error
	walk = func(abs, rel string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		des, err := os.ReadDir(abs)
		if err != nil {
			return fmt.Errorf("cannot read folder %s: %w", abs, err)
		}
		for _, de := range des {
			name := de.Name()
			cabs := filepath.Join(abs, name)
			if strings.HasPrefix(name, internalPrefix) {
				// A temp file left behind by an interrupted download.
				if strings.HasPrefix(name, tmpPrefix) {
					if fi, err := de.Info(); err == nil && fi.Mode().IsRegular() && time.Since(fi.ModTime()) > 24*time.Hour {
						os.Remove(cabs)
					}
				}
				if strings.HasPrefix(name, resumePrefix) {
					if fi, err := de.Info(); err == nil && fi.Mode().IsRegular() && time.Since(fi.ModTime()) > resumeRetention {
						sc.expiredPartials = append(sc.expiredPartials, cabs)
					}
				}
				continue
			}
			if ignored(name) {
				continue
			}
			crel := name
			if rel != "" {
				crel = rel + "/" + name
			}
			if filter.System(crel) {
				sc.systemSkipped = append(sc.systemSkipped, crel)
				continue
			}
			if filter.Skip(crel, true) {
				continue // Ignore; Only include is checked for files below
			}
			lfi, err := os.Lstat(cabs)
			if err != nil {
				if os.IsNotExist(err) {
					continue // removed while scanning
				}
				return fmt.Errorf("cannot read %s: %w", cabs, err)
			}
			fi, serr := os.Stat(cabs)
			link := isLink(lfi, fi)
			if link && !follow {
				sc.blocked = append(sc.blocked, crel)
				continue
			}
			if serr != nil {
				if link {
					sc.blocked = append(sc.blocked, crel)
					sc.warnings = append(sc.warnings, fmt.Sprintf("skipped link %s: its target is not available", crel))
					continue
				}
				if os.IsNotExist(serr) {
					continue
				}
				return fmt.Errorf("cannot read %s: %w", cabs, serr)
			}
			switch {
			case fi.IsDir():
				if filter.TopOnly() {
					continue // Include subfolders is off
				}
				if id := fsx.ID(cabs, fi); id != "" {
					if first, dup := seen[id]; dup {
						sc.blocked = append(sc.blocked, crel)
						sc.warnings = append(sc.warnings, fmt.Sprintf("skipped folder %s: it is the same folder as %s (link loop or duplicate)", crel, first))
						continue
					}
					seen[id] = crel
				}
				sc.items[crel] = litem{IsDir: true}
				if link {
					sc.linkDirs = append(sc.linkDirs, crel)
				}
				if err := walk(cabs, crel); err != nil {
					return err
				}
			case fi.Mode()&(os.ModeDevice|os.ModeNamedPipe|os.ModeSocket|os.ModeCharDevice) == 0:
				if !filter.Included(crel) {
					continue
				}
				sc.items[crel] = litem{Size: fi.Size(), Mtime: fi.ModTime().UnixNano()}
			}
		}
		return nil
	}
	if err := walk(root, ""); err != nil {
		return nil, err
	}
	return sc, nil
}

type remoteScan struct {
	items           map[string]ritem
	blocked         []string
	warnings        []string
	stale           []string // absolute server paths of old temp files
	expiredPartials []string
	systemSkipped   []string
}

// A stamp is the app's date record on a server file: the original modification
// time of the file, plus the size, time and version of the server upload.
// WebDAV may expose the upload time, so the original travels in this record.
// When the server reports a different version, the old record is ignored.
func stampFor(mtime int64, e remote.Entry) string {
	return fmt.Sprintf("%d;%d;%d;%s", mtime, e.Size, e.ModTime.Unix(), e.Version())
}

// stampMtime accepts the older three-field record and the versioned record.
func stampMtime(e remote.Entry) (int64, bool) {
	var mt, size, mod int64
	fields := strings.SplitN(e.Stamp, ";", 4)
	if len(fields) < 3 {
		return 0, false
	}
	metadata := strings.Join(fields[:3], ";")
	if n, err := fmt.Sscanf(metadata, "%d;%d;%d", &mt, &size, &mod); err != nil || n != 3 {
		return 0, false
	}
	if size != e.Size || mod != e.ModTime.Unix() {
		return 0, false
	}
	if len(fields) == 4 {
		if fields[3] != e.Version() || (e.ModTime.IsZero() && e.ETag == "") {
			return 0, false
		}
	} else if e.ModTime.IsZero() {
		return 0, false
	}
	return mt, true
}

func ritemOf(e remote.Entry) ritem {
	it := ritem{IsDir: e.IsDir, Size: e.Size, Mtime: e.ModTime, Ver: e.Version()}
	if mt, ok := stampMtime(e); ok && !e.IsDir {
		it.Mtime = time.Unix(0, mt)
		it.HasSavedDate = true
	}
	return it
}

// scanRemote lists a remote folder tree. Any listing error stops the scan.
func scanRemote(ctx context.Context, c remote.Client, root string, filter *config.Filter) (*remoteScan, error) {
	sc := &remoteScan{items: map[string]ritem{}}
	folded := map[string]string{}
	queue := []string{""}
	for len(queue) > 0 {
		rel := queue[0]
		queue = queue[1:]
		ents, err := c.List(ctx, path.Join(root, rel))
		if err != nil {
			return nil, fmt.Errorf("cannot list remote folder %s: %w", path.Join(root, rel), err)
		}
		for _, e := range ents {
			if strings.HasPrefix(e.Name, internalPrefix) {
				if strings.HasPrefix(e.Name, tmpPrefix) && !e.IsDir && !e.ModTime.IsZero() && time.Since(e.ModTime) > 24*time.Hour {
					sc.stale = append(sc.stale, e.Path)
				}
				if strings.HasPrefix(e.Name, resumePrefix) && !e.IsDir && !e.Unsupported && !e.ModTime.IsZero() && time.Since(e.ModTime) > resumeRetention {
					sc.expiredPartials = append(sc.expiredPartials, e.Path)
				}
				continue
			}
			if ignored(e.Name) {
				continue
			}
			crel := e.Name
			if rel != "" {
				crel = rel + "/" + e.Name
			}
			if filter.System(crel) {
				sc.systemSkipped = append(sc.systemSkipped, crel)
				continue
			}
			if filter.Skip(crel, e.IsDir) {
				continue
			}
			if e.IsDir && filter.TopOnly() {
				continue // Include subfolders is off
			}
			if !SafeRemoteName(e.Name) {
				sc.blocked = append(sc.blocked, crel)
				sc.warnings = append(sc.warnings, fmt.Sprintf("skipped %q: the server reported a name that cannot be used as a file name on this machine", crel))
				continue
			}
			if e.Unsupported {
				sc.blocked = append(sc.blocked, crel)
				sc.warnings = append(sc.warnings, fmt.Sprintf("skipped %s: the SFTP server reported a link or special file", crel))
				continue
			}
			if fsx.CaseInsensitive {
				k := strings.ToLower(crel)
				if first, dup := folded[k]; dup {
					sc.blocked = append(sc.blocked, crel)
					sc.warnings = append(sc.warnings, fmt.Sprintf("skipped %s: this machine cannot hold it next to %s (names differ only by letter case)", crel, first))
					continue
				}
				folded[k] = crel
			}
			sc.items[crel] = ritemOf(e)
			if e.IsDir {
				queue = append(queue, crel)
			}
		}
	}
	return sc, nil
}
