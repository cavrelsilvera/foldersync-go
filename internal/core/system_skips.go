package core

import (
	"fmt"
	"hash/fnv"
	"path"
	"slices"
	"strings"
	"sync"
)

// systemSkips remembers, per pair, which files the temporary files list
// left out last time, so Activity hears about each new set once.
var systemSkips = struct {
	sync.Mutex
	last map[string]uint64
}{last: map[string]uint64{}}

// noteSystemSkips writes one Activity line when the set of files the
// temporary files list skipped differs from the last run's.
func (r *run) noteSystemSkips(local, remote []string) {
	names := slices.Concat(local, remote)
	slices.Sort(names)
	names = slices.Compact(names)
	h := fnv.New64a()
	for _, name := range names {
		fmt.Fprintf(h, "%s\x00", name)
	}
	sum := h.Sum64()
	systemSkips.Lock()
	same := systemSkips.last[r.pair.ID+"|"+r.pair.Local] == sum
	systemSkips.last[r.pair.ID+"|"+r.pair.Local] = sum
	systemSkips.Unlock()
	if same || len(names) == 0 {
		return
	}
	var examples []string
	for _, name := range names {
		if base := path.Base(name); !slices.Contains(examples, base) && len(examples) < 3 {
			examples = append(examples, base)
		}
	}
	what := fmt.Sprintf("%d temporary files", len(names))
	if len(names) == 1 {
		what = "1 temporary file"
	}
	r.logf("info", fmt.Sprintf("Skipped %s (e.g. %s). Turn off 'Skip temporary files' in the pair's Filters to sync them.",
		what, strings.Join(examples, ", ")))
}
