package core

import (
	"context"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/remote"
)

func TestBandwidthLimitText(t *testing.T) {
	for text, want := range map[string]int{"": 0, " 0 ": 0, "2": 2048, "1.5": 1536, "0,5": 512, "0.0001": 1} {
		if got, err := ParseLimitMiB(text); err != nil || got != want {
			t.Errorf("ParseLimitMiB(%q) = %d, %v, want %d", text, got, err, want)
		}
	}
	for _, text := range []string{"fast", "-1", "1e12"} {
		if _, err := ParseLimitMiB(text); err == nil {
			t.Errorf("ParseLimitMiB(%q) accepted", text)
		}
	}
	if FormatLimitMiB(0) != "" || FormatLimitMiB(1536) != "1.5" || FormatLimitMiB(20480) != "20" {
		t.Errorf("FormatLimitMiB: %q %q %q", FormatLimitMiB(0), FormatLimitMiB(1536), FormatLimitMiB(20480))
	}
}

// Pairs on one connection share its limiters, and a saved change reaches
// transfers that are already running.
func TestConnectionLimitIsSharedAndFollowsTheSetting(t *testing.T) {
	a := &App{}
	profile := config.Connection{ID: "c1", Protocol: config.ProtocolSFTP, SFTP: config.SFTPServer{LimitKBps: 512}}
	up, down := a.limiters(profile)
	if up.Rate() != 512<<10 || down.Rate() != 512<<10 || up == down {
		t.Fatalf("limiters: %d %d", up.Rate(), down.Rate())
	}
	profile.SFTP.LimitKBps = 0
	again, _ := a.limiters(profile)
	if again != up || up.Rate() != 0 {
		t.Fatalf("the saved limit did not reach the running limiter: %d", up.Rate())
	}
	other, _ := a.limiters(config.Connection{ID: "c2", Protocol: config.ProtocolSFTP})
	if other == up {
		t.Fatal("two connections share one limiter")
	}
}

// An FTP connection keeps its own limiters, apart from an SFTP or WebDAV
// connection with the same ID.
func TestFTPConnectionLimit(t *testing.T) {
	a := &App{}
	profile := config.Connection{ID: "c1", Protocol: config.ProtocolFTP, FTP: config.FTPServer{LimitKBps: 2048}}
	up, down := a.limiters(profile)
	if up.Rate() != 2<<20 || down.Rate() != 2<<20 {
		t.Fatalf("limiters: %d %d", up.Rate(), down.Rate())
	}
	for _, protocol := range []string{config.ProtocolSFTP, config.ProtocolWebDAV} {
		if other, _ := a.limiters(config.Connection{ID: "c1", Protocol: protocol}); other == up {
			t.Fatalf("FTP shares its limiter with %s", protocol)
		}
	}
	profile.FTP.LimitKBps = 512
	if again, _ := a.limiters(profile); again != up || up.Rate() != 512<<10 {
		t.Fatalf("the saved FTP limit did not reach the running limiter: %d", up.Rate())
	}
}

func TestLimiterPacesEvenly(t *testing.T) {
	var l remote.Limiter
	l.SetRate(1 << 20)
	start := time.Now()
	for range 32 {
		if err := l.Wait(context.Background(), 16<<10); err != nil {
			t.Fatal(err)
		}
	}
	// 512 KiB at 1 MiB/s is half a second, less the 50 ms an idle limiter may spend at once.
	if took := time.Since(start); took < 400*time.Millisecond || took > 700*time.Millisecond {
		t.Errorf("512 KiB at 1 MiB/s took %v", took)
	}
	var none *remote.Limiter
	if none.Wait(context.Background(), 1<<30) != nil || !none.TryTake(1<<30) || none.Chunk(32<<10) != 32<<10 {
		t.Error("a nil limiter must not limit")
	}
}
