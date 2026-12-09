package desktop

import "testing"

func TestServerPathsShortenInTheMiddle(t *testing.T) {
	width := func(s string) int { return len([]rune(s)) }
	text := "Default WebDAV  /follow-me/AI-Chrome/backups/2026 December/weekly sets"
	if got := fitServerPath(text, 100, width); got != text {
		t.Errorf("a path that fits changed: %q", got)
	}
	if got, want := fitServerPath(text, 50, width), "Default WebDAV  /…/2026 December/weekly sets"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
