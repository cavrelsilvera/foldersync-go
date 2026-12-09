package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCheckIntervalDefaultsAndClamps(t *testing.T) {
	for in, want := range map[int]int{0: 60, 5: 15, 15: 15, 90: 90, 3600: 3600, 99999: 3600, -4: 15} {
		if got := ClampCheckSeconds(in); got != want {
			t.Errorf("ClampCheckSeconds(%d) = %d, want %d", in, got, want)
		}
	}
	if got := (Pair{}).CheckInterval(time.Minute); got != time.Minute {
		t.Errorf("a pair without its own interval uses %v, want the 1 minute default", got)
	}
	if got := (Pair{CheckSeconds: 7}).CheckInterval(time.Minute); got != 15*time.Second {
		t.Errorf("a 7 second interval was not raised to the minimum: %v", got)
	}
}

func TestOutOfRangeCheckIntervalIsClampedOnLoad(t *testing.T) {
	dir := t.TempDir()
	data := `{"pairs":[{"id":"a","local":"C:\\a","remote":"/a","checkSeconds":2},{"id":"b","local":"C:\\b","remote":"/b"},{"id":"c","local":"C:\\c","remote":"/c","checkSeconds":86400}]}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	pairs := f.Get().Pairs
	if pairs[0].CheckSeconds != 15 || pairs[1].CheckSeconds != 0 || pairs[2].CheckSeconds != 3600 {
		t.Fatalf("intervals after load: %d, %d, %d", pairs[0].CheckSeconds, pairs[1].CheckSeconds, pairs[2].CheckSeconds)
	}
}
