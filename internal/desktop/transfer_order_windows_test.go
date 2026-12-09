package desktop

import (
	"slices"
	"testing"
)

func orderRow(id uint64, name string, active bool, speed int64) transferRow {
	return transferRow{key: transferRowKey{id: id}, name: name, inFlight: active, speed: speed, eta: -1, size: int64(id)}
}

func ids(rows []transferRow) []uint64 {
	var out []uint64
	for _, row := range rows {
		out = append(out, row.key.id)
	}
	return out
}

func TestTransfersKeepTheirPlaceWhileRunning(t *testing.T) {
	bySpeed := transferSort{Column: transferSpeedColumn, Descending: true}
	first := arrangeTransfers(nil, []transferRow{orderRow(1, "a", true, 10), orderRow(2, "b", true, 30), orderRow(3, "c", true, 20)}, bySpeed, false)
	if got := ids(first); !slices.Equal(got, []uint64{2, 3, 1}) {
		t.Fatalf("first sort by speed: %v", got)
	}
	// Speeds change on a progress tick; nothing moves.
	tick := arrangeTransfers(first, []transferRow{orderRow(1, "a", true, 90), orderRow(2, "b", true, 1), orderRow(3, "c", true, 50)}, bySpeed, false)
	if got := ids(tick); !slices.Equal(got, []uint64{2, 3, 1}) {
		t.Fatalf("a progress tick reordered the list: %v", got)
	}
	// Clicking the header again sorts the current values.
	resorted := arrangeTransfers(tick, tick, bySpeed, true)
	if got := ids(resorted); !slices.Equal(got, []uint64{1, 3, 2}) {
		t.Fatalf("a header click did not sort: %v", got)
	}
}

func TestFinishedTransfersMoveBelowActiveOnce(t *testing.T) {
	start := arrangeTransfers(nil, []transferRow{
		orderRow(1, "a", true, 5), orderRow(2, "b", true, 5), orderRow(3, "c", true, 5), orderRow(4, "old", false, -1),
	}, startOrder, false)
	if got := ids(start); !slices.Equal(got, []uint64{1, 2, 3, 4}) {
		t.Fatalf("start order: %v", got)
	}
	// File 2 finishes: it moves into the finished group, by start order.
	done := arrangeTransfers(start, []transferRow{
		orderRow(1, "a", true, 5), orderRow(2, "b", false, -1), orderRow(3, "c", true, 5), orderRow(4, "old", false, -1),
	}, startOrder, false)
	if got := ids(done); !slices.Equal(got, []uint64{1, 3, 2, 4}) {
		t.Fatalf("after file 2 finished: %v", got)
	}
	// A new transfer joins the active group; finished rows stay at the bottom.
	added := arrangeTransfers(done, append(slices.Clone(done), orderRow(5, "e", true, 5)), startOrder, false)
	if got := ids(added); !slices.Equal(got, []uint64{1, 3, 5, 2, 4}) {
		t.Fatalf("after a new transfer: %v", got)
	}
}

func TestUnknownTimeLeftSortsLast(t *testing.T) {
	rows := []transferRow{orderRow(1, "a", true, 0), orderRow(2, "b", true, 0), orderRow(3, "c", true, 0)}
	rows[0].eta, rows[1].eta, rows[2].eta = -1, 30, 10
	for _, descending := range []bool{false, true} {
		got := ids(arrangeTransfers(nil, rows, transferSort{Column: transferTimeColumn, Descending: descending}, true))
		if got[2] != 1 {
			t.Errorf("descending %v: %v, want the unknown time last", descending, got)
		}
	}
}
