package desktop

import (
	"cmp"
	"slices"
	"strings"
)

// transferSort is the Transfers sort the user picked; column -1 keeps the
// order in which the transfers started.
type transferSort struct {
	Column     int  `json:"column"`
	Descending bool `json:"descending,omitempty"`
}

var startOrder = transferSort{Column: -1}

// finishedGroup puts active transfers above finished ones.
func finishedGroup(row transferRow) int {
	if row.inFlight {
		return 0
	}
	return 1
}

// compare orders two rows of one group by the sort column, then by start.
func (s transferSort) compare(a, b transferRow) int {
	c := 0
	switch s.Column {
	case transferFileColumn:
		c = cmp.Or(strings.Compare(strings.ToLower(a.name), strings.ToLower(b.name)), strings.Compare(a.parent, b.parent))
	case transferDirectionColumn:
		c = cmp.Or(strings.Compare(a.cells[transferDirectionColumn], b.cells[transferDirectionColumn]), strings.Compare(a.pair, b.pair))
	case transferSizeColumn:
		c = cmp.Compare(a.size, b.size)
	case transferSpeedColumn:
		c = cmp.Compare(a.speed, b.speed)
	case transferTimeColumn:
		c = compareUnknownLast(a.eta, b.eta, s.Descending)
	case transferStatusColumn:
		c = cmp.Or(cmp.Compare(a.progress, b.progress), strings.Compare(a.cells[transferStatusColumn], b.cells[transferStatusColumn]))
	}
	if s.Descending {
		c = -c
	}
	return cmp.Or(c, cmp.Compare(a.key.id, b.key.id))
}

// compareUnknownLast keeps an unknown time left (negative) at the end
// whichever way the column is sorted.
func compareUnknownLast(a, b float64, descending bool) int {
	last := 1
	if descending {
		last = -1
	}
	switch {
	case a < 0 && b < 0:
		return 0
	case a < 0:
		return last
	case b < 0:
		return -last
	}
	return cmp.Compare(a, b)
}

func (s transferSort) less(a, b transferRow) int {
	return cmp.Or(cmp.Compare(finishedGroup(a), finishedGroup(b)), s.compare(a, b))
}

// arrangeTransfers orders rows for display. Rows keep the places they had in
// previous, so progress never reorders the list. The whole list is sorted
// again only when resort is set or a new transfer appears; a transfer that
// finished moves once, into its sorted place among the finished rows.
func arrangeTransfers(previous, rows []transferRow, sort transferSort, resort bool) []transferRow {
	byKey := make(map[transferRowKey]transferRow, len(rows))
	for _, row := range rows {
		byKey[row.key] = row
	}
	known := make(map[transferRowKey]bool, len(previous))
	for _, row := range previous {
		known[row.key] = true
	}
	for _, row := range rows {
		if !known[row.key] {
			resort = true
			break
		}
	}
	if resort {
		sorted := slices.Clone(rows)
		slices.SortStableFunc(sorted, sort.less)
		return sorted
	}
	var kept, moved []transferRow
	for _, old := range previous {
		row, ok := byKey[old.key]
		switch {
		case !ok:
		case finishedGroup(row) != finishedGroup(old):
			moved = append(moved, row)
		default:
			kept = append(kept, row)
		}
	}
	for _, row := range moved {
		at, _ := slices.BinarySearchFunc(kept, row, func(existing, target transferRow) int {
			if sort.less(existing, target) < 0 {
				return -1
			}
			return 1
		})
		kept = slices.Insert(kept, at, row)
	}
	return kept
}
