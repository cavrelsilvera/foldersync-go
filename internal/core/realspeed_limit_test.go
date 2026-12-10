package core

import (
	"os"
	"strconv"
	"testing"

	"foldersync/internal/remote"
)

// TestRealSFTPSpeedLimit runs the speed test with both directions limited to
// FSYNC_SPEED_LIMIT_MIB MiB/s (default 5). FSYNC_SPEED_MIB defaults to 200.
func TestRealSFTPSpeedLimit(t *testing.T) {
	limit, err := strconv.Atoi(os.Getenv("FSYNC_SPEED_LIMIT_MIB"))
	if err != nil || limit <= 0 {
		limit = 5
	}
	link := openSpeedLink(t)
	var up, down remote.Limiter
	up.SetRate(int64(limit) << 20)
	down.SetRate(int64(limit) << 20)
	link.client.SetLimiters(&up, &down)
	label := "limit " + strconv.Itoa(limit) + " MiB/s"
	gotUp, gotDown := speedRoundTrip(t, link, label, speedSizeMiB(200)<<20)
	for _, got := range []float64{gotUp, gotDown} {
		if got > float64(limit)*1.1 {
			t.Errorf("%.1f MiB/s is above the %d MiB/s limit", got, limit)
		}
	}
}
