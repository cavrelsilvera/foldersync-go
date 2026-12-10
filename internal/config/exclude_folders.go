package config

import (
	"errors"
	"fmt"
	"path"
	"runtime"
	"slices"
	"strings"
)

// Excluded folders are plain relative paths from the pair folder, kept apart
// from the Ignore patterns so a folder tree can show and change them without
// reading patterns. Letter case counts the same way as in the patterns:
// ignored on Windows, exact elsewhere.

// folderKey is the form two folder paths are compared in.
func folderKey(rel string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(rel)
	}
	return rel
}

// CleanFolder turns a folder path into the stored form: / separators, no
// leading or trailing slash. It refuses the pair folder itself and paths
// that leave it.
func CleanFolder(rel string) (string, error) {
	rel = strings.Trim(strings.ReplaceAll(strings.TrimSpace(rel), `\`, "/"), "/")
	if rel == "" || rel == "." {
		return "", errors.New("choose a folder inside the pair folder")
	}
	clean := path.Clean(rel)
	if clean == ".." || strings.HasPrefix(clean, "../") || slices.Contains(strings.Split(rel, "/"), "..") {
		return "", fmt.Errorf("%q is outside the pair folder", rel)
	}
	return clean, nil
}

// inFolder reports whether rel is folder or lies below it; both in key form.
func inFolder(rel, folder string) bool {
	return rel == folder || strings.HasPrefix(rel, folder+"/")
}

// normalizeFolders cleans the list, drops repeats and folders inside another
// excluded folder, and sorts it.
func normalizeFolders(list []string) ([]string, error) {
	var out []string
	for _, rel := range list {
		clean, err := CleanFolder(rel)
		if err != nil {
			return nil, fmt.Errorf("excluded folder: %w", err)
		}
		out = append(out, clean)
	}
	slices.SortFunc(out, func(a, b string) int { return strings.Compare(folderKey(a), folderKey(b)) })
	var kept []string
	for _, rel := range out {
		key := folderKey(rel)
		if slices.ContainsFunc(kept, func(k string) bool { return inFolder(key, folderKey(k)) }) {
			continue // the same folder, or inside one already kept
		}
		kept = append(kept, rel)
	}
	return kept, nil
}

// ExcludeFolder leaves a folder out of the sync. Excluded folders below it
// are now covered by it, so they are removed from the list.
func ExcludeFolder(list []string, rel string) ([]string, error) {
	clean, err := CleanFolder(rel)
	if err != nil {
		return list, err
	}
	key := folderKey(clean)
	var out []string
	for _, f := range list {
		if !inFolder(folderKey(f), key) {
			out = append(out, f)
		}
	}
	return normalizeFolders(append(out, clean))
}

// IncludeFolder takes a folder back into the sync, together with any excluded
// folders below it. A folder inside an excluded folder cannot be taken back
// on its own: include the excluded folder above it first.
func IncludeFolder(list []string, rel string) ([]string, error) {
	clean, err := CleanFolder(rel)
	if err != nil {
		return list, err
	}
	key := folderKey(clean)
	if above := ExcludedAbove(list, clean); above != "" {
		return list, fmt.Errorf("%q is inside the excluded folder %q; include that folder first", clean, above)
	}
	var out []string
	for _, f := range list {
		if !inFolder(folderKey(f), key) {
			out = append(out, f)
		}
	}
	return out, nil
}

// ExcludedAbove returns the excluded folder that holds rel, not counting rel
// itself, or "" when there is none.
func ExcludedAbove(list []string, rel string) string {
	key := folderKey(rel)
	for _, f := range list {
		if fk := folderKey(f); fk != key && inFolder(key, fk) {
			return f
		}
	}
	return ""
}

// FolderExcluded reports whether rel is in the list itself.
func FolderExcluded(list []string, rel string) bool {
	key := folderKey(rel)
	return slices.ContainsFunc(list, func(f string) bool { return folderKey(f) == key })
}

// FolderHasExcluded reports whether a folder below rel is excluded, which
// makes rel partly synced. rel "" is the pair folder.
func FolderHasExcluded(list []string, rel string) bool {
	key := folderKey(rel)
	for _, f := range list {
		if fk := folderKey(f); fk != key && (key == "" || strings.HasPrefix(fk, key+"/")) {
			return true
		}
	}
	return false
}

// excludedFolder reports whether rel lies in one of the filter's excluded
// folders.
func (f *Filter) excludedFolder(rel string) bool {
	if f == nil || len(f.folders) == 0 {
		return false
	}
	key := folderKey(rel)
	for _, folder := range f.folders {
		if inFolder(key, folder) {
			return true
		}
	}
	return false
}

// IgnoredBy returns the Ignore line or the temporary-files pattern that
// leaves rel itself out, or "" when none does.
func (f *Filter) IgnoredBy(rel string) string {
	if f == nil {
		return ""
	}
	for i, re := range f.ignore {
		if re.MatchString(rel) {
			return f.ignoreLines[i]
		}
	}
	for i, re := range f.system {
		if re.MatchString(rel) {
			return TempPatterns[i]
		}
	}
	return ""
}
