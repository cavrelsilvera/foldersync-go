package config

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"regexp/syntax"
	"runtime"
	"strings"
)

// RegexPrefix starts a filter line that holds a regular expression (Go RE2).
const RegexPrefix = "re:"

// Filter decides which files of a pair take part in a sync. Paths are
// relative to the pair folder and use / on every system.
type Filter struct {
	include, ignore []*regexp.Regexp
	ignoreLines     []string         // the Ignore lines, for IgnoredBy
	topOnly         bool             // files directly in the pair folder only
	skipRoot        bool             // no files directly in the pair folder
	system          []*regexp.Regexp // TempPatterns, when the pair skips them
	folders         []string         // excluded folders, in folderKey form
}

// FilterLines splits a multi-line box into pattern lines. Blank lines and
// lines starting with # are left out.
func FilterLines(text string) []string {
	var lines []string
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	return lines
}

func cleanLines(list []string) []string { return FilterLines(strings.Join(list, "\n")) }

// NewFilter compiles a pair's filter lists. Both empty gives a nil filter,
// which keeps every file.
func NewFilter(include, ignore []string) (*Filter, error) {
	include, ignore = cleanLines(include), cleanLines(ignore)
	if len(include) == 0 && len(ignore) == 0 {
		return nil, nil
	}
	f := &Filter{}
	for _, list := range []struct {
		lines []string
		out   *[]*regexp.Regexp
		box   string
	}{{include, &f.include, "Only include"}, {ignore, &f.ignore, "Ignore"}} {
		for _, line := range list.lines {
			re, err := CompilePattern(line)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", list.box, err)
			}
			*list.out = append(*list.out, re)
		}
	}
	f.ignoreLines = ignore
	return f, nil
}

// CompilePattern turns one filter line into a regular expression. A line
// without a slash matches the name in any folder; with a slash it matches
// the path from the pair folder. Letter case is ignored on Windows.
func CompilePattern(line string) (*regexp.Regexp, error) {
	fold := ""
	if runtime.GOOS == "windows" {
		fold = "(?i)"
	}
	if expr, ok := strings.CutPrefix(line, RegexPrefix); ok {
		re, err := regexp.Compile(fold + strings.TrimSpace(expr))
		if err != nil {
			return nil, fmt.Errorf("%q is not a valid regular expression: %s", line, reason(err))
		}
		return re, nil
	}
	glob := strings.TrimPrefix(line, "/")
	glob = strings.TrimSuffix(glob, "/")
	if glob == "" {
		return nil, fmt.Errorf("%q matches nothing", line)
	}
	expr := globExpr(glob)
	if !strings.HasPrefix(line, "/") && !strings.Contains(glob, "/") {
		expr = "(?:^|/)" + expr // the name in any folder
	} else {
		expr = "^" + expr
	}
	return regexp.Compile(fold + expr + "$")
}

func reason(err error) string {
	var bad *syntax.Error
	if errors.As(err, &bad) {
		return fmt.Sprintf("%s in %q", bad.Code, strings.TrimPrefix(bad.Expr, "(?i)"))
	}
	return err.Error()
}

// globExpr translates wildcards: * and ? stay inside one folder level,
// ** crosses folders, and [abc] or [!abc] matches one character.
func globExpr(glob string) string {
	var b strings.Builder
	for i := 0; i < len(glob); i++ {
		c := glob[i]
		switch {
		case strings.HasPrefix(glob[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(glob[i:], "**"):
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		case c == '[':
			end := strings.IndexByte(glob[i+1:], ']')
			if end <= 0 {
				b.WriteString(`\[`)
				continue
			}
			class := glob[i+1 : i+1+end]
			if class[0] == '!' {
				class = "^" + class[1:]
			}
			b.WriteString("[" + strings.ReplaceAll(class, `\`, `\\`) + "]")
			i += end + 1
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return b.String()
}

// Skip reports whether rel stays out of the sync. Ignore wins over Only
// include; Only include applies to files, so folders are still searched.
func (f *Filter) Skip(rel string, dir bool) bool {
	if f == nil {
		return false
	}
	if f.topOnly && strings.Contains(rel, "/") {
		return true
	}
	if matchAny(f.ignore, rel) || matchAny(f.system, rel) || f.excludedFolder(rel) {
		return true
	}
	return !dir && !f.Included(rel)
}

// Ignored reports whether rel or one of its folders matches Ignore.
func (f *Filter) Ignored(rel string) bool {
	if f == nil {
		return false
	}
	if f.topOnly && strings.Contains(rel, "/") || f.excludedFolder(rel) {
		return true
	}
	for p := rel; p != "." && p != "/" && p != ""; p = path.Dir(p) {
		if matchAny(f.ignore, p) || matchAny(f.system, p) {
			return true
		}
	}
	return false
}

// Included reports whether a file at rel passes Only include and, when the
// pair leaves them out, is not directly in the pair folder.
func (f *Filter) Included(rel string) bool {
	if f == nil {
		return true
	}
	if f.skipRoot && !strings.Contains(rel, "/") {
		return false
	}
	return len(f.include) == 0 || matchAny(f.include, rel)
}

func matchAny(list []*regexp.Regexp, rel string) bool {
	for _, re := range list {
		if re.MatchString(rel) {
			return true
		}
	}
	return false
}

// TempPatterns are the files "Skip temporary files" leaves out. Names the
// engine always skips (@eaDir, Thumbs.db, ~$*, ...) are not repeated here.
var TempPatterns = []string{"*.tmp", "*.temp"}

// systemFilter ignores letter case on every system: X.TMP is as much a
// temporary file on Linux as on Windows.
var systemFilter = func() []*regexp.Regexp {
	var list []*regexp.Regexp
	for _, line := range TempPatterns {
		list = append(list, regexp.MustCompile("(?i)"+strings.TrimPrefix(mustPattern(line), "(?i)")))
	}
	return list
}()

func mustPattern(line string) string {
	re, err := CompilePattern(line)
	if err != nil {
		panic(err)
	}
	return re.String()
}

// PairFilter is NewFilter for a pair, plus its Include subfolders and
// Skip temporary files choices. A pair that keeps every file in
// every folder gets a nil filter.
func PairFilter(p Pair) (*Filter, error) {
	f, err := NewFilter(p.Include, p.Ignore)
	if err != nil || !p.SkipSubfolders && !p.SkipRootFiles && p.SyncTempFiles && len(p.ExcludeFolders) == 0 {
		return f, err
	}
	if f == nil {
		f = &Filter{}
	}
	f.topOnly, f.skipRoot = p.SkipSubfolders, p.SkipRootFiles
	for _, folder := range p.ExcludeFolders {
		if clean, err := CleanFolder(folder); err == nil {
			f.folders = append(f.folders, folderKey(clean))
		}
	}
	if !p.SyncTempFiles {
		f.system = systemFilter
	}
	return f, nil
}

// System reports whether rel itself matches the temporary files list.
func (f *Filter) System(rel string) bool { return f != nil && matchAny(f.system, rel) }

// TopOnly reports whether only files directly in the pair folder sync.
func (f *Filter) TopOnly() bool { return f != nil && f.topOnly }

// OutOfScope reports whether a path is left alone by the sync: never
// copied, deleted or forgotten. A record of it stays as it is.
func (f *Filter) OutOfScope(rel string, dir bool) bool {
	if f == nil {
		return false
	}
	if f.topOnly && (dir && rel != "" || strings.Contains(rel, "/")) {
		return true
	}
	return f.Ignored(rel) || !dir && !f.Included(rel)
}
