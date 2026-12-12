package core

import (
	"os"
	"strings"
	"syscall"
	"testing"
)

func TestShareNames(t *testing.T) {
	for _, c := range []struct {
		in, want string
		network  bool
	}{
		{`\\nas\share\photos\a.jpg`, `\\nas\share`, true},
		{`\\nas\share`, `\\nas\share`, true},
		{`\\?\UNC\nas\share\photos`, `\\nas\share`, true},
		{`\\?\unc\nas\share\photos`, `\\nas\share`, true},
		{`\\?\C:\photos`, `\\?\C:`, false},
		{`\\.\pipe\x`, `\\.\pipe`, false},
		{`Z:\photos`, `Z:`, false},
	} {
		if got := networkPath(c.in); got != c.network {
			t.Errorf("networkPath(%s) = %v", c.in, got)
		}
		if got := shareName(c.in); got != c.want {
			t.Errorf("shareName(%s) = %q, want %q", c.in, got, c.want)
		}
	}
}

// Errors from a share explain themselves without touching the network.
func TestShareErrorMessages(t *testing.T) {
	p := `\\?\UNC\nas\share\photos`
	f, ok := describeShareError(&os.PathError{Op: "open", Path: p, Err: syscall.Errno(errBadNetName)}, p)
	if !ok || !strings.Contains(f.Text(), `can't reach the network folder \\nas\share`) {
		t.Errorf("bad net name: %q", f.Text())
	}
	f, ok = describeShareError(&os.PathError{Op: "open", Path: p, Err: syscall.Errno(errLogonFailure)}, p)
	if !ok || !strings.Contains(f.Text(), "File Explorer") {
		t.Errorf("logon failure: %q", f.Text())
	}
	f, ok = describeShareError(&os.PathError{Op: "open", Path: p, Err: syscall.Errno(5)}, p)
	if !ok || !strings.Contains(f.Text(), `isn't allowed to use \\nas\share`) {
		t.Errorf("access denied: %q", f.Text())
	}
}