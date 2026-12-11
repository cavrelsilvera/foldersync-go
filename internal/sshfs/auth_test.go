package sshfs

import (
	"errors"
	"testing"
)

func TestSignInRejected(t *testing.T) {
	cases := map[string]bool{
		"ssh: handshake failed: ssh: unable to authenticate, attempted methods [none password], no supported methods remain": true,
		"ssh: handshake failed: ssh: disconnect, reason 2: Too many authentication failures":                                 true,
		"ssh: disconnect, reason 14: No more authentication methods available":                                               true,
		"ssh: handshake failed: EOF":                       false,
		"ssh: handshake failed: host key mismatch":         false,
		"dial tcp 10.0.0.1:22: connect: connection refused": false,
	}
	for msg, want := range cases {
		if got := SignInRejected(errors.New(msg)); got != want {
			t.Errorf("%q: got %v, want %v", msg, got, want)
		}
	}
}
