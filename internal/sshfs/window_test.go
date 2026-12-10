package sshfs

import (
	"testing"
	"time"
)

// The upload window holds about one second of measured speed, from the
// starting 2 MiB up to 16 MiB.
func TestUploadWindowFollowsTheMeasuredSpeed(t *testing.T) {
	for _, c := range []struct {
		bytes   int64
		elapsed time.Duration
		want    int
	}{
		{0, 0, pipelineRequests},
		{1 << 20, time.Second, pipelineRequests},           // 1 MiB/s keeps the starting window
		{8 << 20, time.Second, 256},                        // 8 MiB/s: 8 MiB in flight
		{30 << 20, 250 * time.Millisecond, uploadRequests}, // 120 MiB/s: capped at 16 MiB
	} {
		if got := uploadWindow(c.bytes, c.elapsed); got != c.want {
			t.Errorf("uploadWindow(%d, %v) = %d, want %d", c.bytes, c.elapsed, got, c.want)
		}
	}
	if pipelineWindow != 16<<20 {
		t.Errorf("resume replay is %d bytes, want 16 MiB", pipelineWindow)
	}
}
