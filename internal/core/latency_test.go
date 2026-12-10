package core

import (
	"bytes"
	"context"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/remote"
	"foldersync/internal/sshfs"
)

// delayLine forwards TCP to target and delivers every byte oneWay later, in
// order, like a link with a round trip of twice that.
func delayLine(t *testing.T, target string, oneWay time.Duration) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	type piece struct {
		data []byte
		due  time.Time
	}
	pump := func(from, to net.Conn) {
		queue := make(chan piece, 1<<16)
		go func() {
			defer to.Close()
			for p := range queue {
				time.Sleep(time.Until(p.due))
				if _, err := to.Write(p.data); err != nil {
					return
				}
			}
		}()
		defer close(queue)
		for {
			buf := make([]byte, 64<<10)
			n, err := from.Read(buf)
			if n > 0 {
				queue <- piece{buf[:n], time.Now().Add(oneWay)}
			}
			if err != nil {
				return
			}
		}
	}
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", target)
			if err != nil {
				in.Close()
				continue
			}
			go pump(in, out)
			go pump(out, in)
		}
	}()
	return ln.Addr().String()
}

func randomFile(t *testing.T, name string, size int) []byte {
	t.Helper()
	data := make([]byte, size)
	rand.Read(data)
	if err := os.WriteFile(name, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return data
}

// transferOverLink syncs one file of size bytes each way over a link with a
// 30 ms round trip and returns the upload and download rates in MiB/s.
func transferOverLink(t *testing.T, size int, limitKBps int64) (up, down float64) {
	t.Helper()
	address, pin, nas, _ := startTestSFTP(t)
	slow := delayLine(t, address, 15*time.Millisecond)
	for _, direction := range []string{config.DirUpload, config.DirDownload} {
		e := newEnv(t)
		source, destination := e.local, nas
		if direction == config.DirDownload {
			source, destination = nas, e.local
		}
		name := direction + ".bin"
		want := randomFile(t, filepath.Join(source, name), size)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		client, err := sshfs.New(ctx, slow, "test", "pass", pin)
		if err != nil {
			t.Fatal(err)
		}
		var upload, download remote.Limiter
		upload.SetRate(limitKBps << 10)
		download.SetRate(limitKBps << 10)
		client.SetLimiters(&upload, &download)
		pair := config.Pair{ID: "link-" + direction, Direction: direction, Transport: config.ProtocolSFTP, Local: e.local, Remote: "/"}
		var monitor transferMonitor
		sum, err := syncPairWithMonitor(ctx, pair, "test", client, e.db, manualSync, func(_, _ string) {}, &monitor)
		client.Close()
		cancel()
		if err != nil || sum.Errors != 0 || sum.Uploaded+sum.Downloaded != 1 {
			t.Fatalf("%s over the slow link: %+v, %v", direction, sum, err)
		}
		got, err := os.ReadFile(filepath.Join(destination, name))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s arrived with different content: %v", direction, err)
		}
		var view TransferView
		for _, v := range monitor.snapshot() {
			if v.File == name {
				view = v
			}
		}
		rate := float64(size) / (1 << 20) / view.Finished.Sub(view.Started).Seconds()
		if direction == config.DirUpload {
			up = rate
		} else {
			down = rate
		}
		os.Remove(filepath.Join(nas, name))
	}
	return up, down
}

// The window keeps requests in flight across round trips: with one packet per
// round trip, 30 ms allows about 1 MiB/s.
func TestSFTPWindowOutrunsTheRoundTrip(t *testing.T) {
	up, down := transferOverLink(t, 24<<20, 0)
	t.Logf("30 ms round trip, full bandwidth: upload %.1f MiB/s, download %.1f MiB/s", up, down)
	if up < 20 || down < 20 {
		t.Errorf("upload %.1f MiB/s and download %.1f MiB/s over a 30 ms link; the window should carry well over 20", up, down)
	}
}

func TestSFTPBandwidthLimitHoldsItsRate(t *testing.T) {
	const limitKBps = 2 << 10
	up, down := transferOverLink(t, 6<<20, limitKBps)
	t.Logf("30 ms round trip, 2 MiB/s limit: upload %.2f MiB/s, download %.2f MiB/s", up, down)
	for direction, rate := range map[string]float64{"upload": up, "download": down} {
		if rate < 1.6 || rate > 2.1 {
			t.Errorf("%s ran at %.2f MiB/s under a 2 MiB/s limit", direction, rate)
		}
	}
}
