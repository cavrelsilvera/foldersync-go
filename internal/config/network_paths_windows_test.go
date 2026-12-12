package config

import "testing"

// Network folders are accepted and only cleaned, never rewritten to a drive.
func TestNetworkLocalFolders(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`\\nas\share\photos`, `\\nas\share\photos`},
		{`\\nas\share\photos\`, `\\nas\share\photos`},
		{`\\nas\share`, `\\nas\share`},
		{`//nas/share/photos/`, `\\nas\share\photos`},
		{`\\nas\share\a\..\photos`, `\\nas\share\photos`},
		{`\\?\UNC\nas\share\photos\`, `\\?\UNC\nas\share\photos`},
		{`Z:\photos\`, `Z:\photos`},
		{`Z:/photos`, `Z:\photos`},
	} {
		p := Pair{Local: c.in, Remote: "/"}
		if err := p.Normalize(); err != nil {
			t.Errorf("%s: %v", c.in, err)
			continue
		}
		if p.Local != c.want {
			t.Errorf("%s became %q, want %q", c.in, p.Local, c.want)
		}
	}
	p := Pair{Local: `\share\photos`, Remote: "/"}
	if err := p.Normalize(); err == nil {
		t.Error(`\share\photos without a server was accepted`)
	}
}
