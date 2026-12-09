package dav

import (
	"errors"
	"net"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

func TestWindowsSocketErrorsAreClassified(t *testing.T) {
	for n, want := range map[uintptr]string{10013: "blocked", 10061: "refused", 10060: "timeout", 10051: "unreachable", 10065: "unreachable", 5: ""} {
		if got := classifyErrno("windows", n); got != want {
			t.Fatalf("windows errno %d = %q, want %q", n, got, want)
		}
	}
}

// The operating system denies the connect call (Windows reports this as
// error 10013). The message must say the block is local and keep the original.
func TestBlockedConnectionIsExplained(t *testing.T) {
	accessDenied := syscall.EACCES
	if runtime.GOOS == "windows" {
		accessDenied = syscall.Errno(10013) // WSAEACCES
	}
	raw := &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", accessDenied)}
	err := Explain(raw, "nas.example.com:5006")
	msg := err.Error()
	if !strings.HasPrefix(msg, "TCP: ") || !strings.Contains(msg, "never left this computer") || !strings.Contains(msg, raw.Error()) {
		t.Fatalf("got %q", msg)
	}
	if !errors.Is(err, accessDenied) {
		t.Fatal("the original error must stay reachable")
	}
	if Explain(err, "x") != err {
		t.Fatal("an explained error must not be explained twice")
	}
}
