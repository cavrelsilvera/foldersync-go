package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestPairFolderChecksNameTheField(t *testing.T) {
	local, _ := filepath.Abs("airlocker-out")
	for _, c := range []struct {
		name, local, remote, want string
	}{
		{"server top folder", local, "/", ""},
		{"no local folder", "", "/", "enter the local folder"},
		{"no remote folder", local, "", "enter the remote folder"},
		{"relative local folder", "out", "/", "absolute path"},
	} {
		p := Pair{Local: c.local, Remote: c.remote}
		err := p.Normalize()
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
		if c.want == "" && p.Remote != "/" {
			t.Errorf("%s: remote became %q", c.name, p.Remote)
		}
	}
}
