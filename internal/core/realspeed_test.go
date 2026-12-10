package core

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/sshfs"
)

// The speed tests measure a saved SFTP connection of the real app. They are
// skipped unless FSYNC_SPEED_DIR names the app's data folder and
// FSYNC_SPEED_HOST a part of the connection's address. They write one
// scratch file, .fsync-speedtest-…, into FSYNC_SPEED_REMOTE (default: the
// server folder of the first pair on that connection) and delete it again.
// FSYNC_SPEED_MIB sets its size (default 1024).

type speedLink struct {
	client *sshfs.Client
	remote string
}

func openSpeedLink(t *testing.T) speedLink {
	t.Helper()
	dir, host := os.Getenv("FSYNC_SPEED_DIR"), os.Getenv("FSYNC_SPEED_HOST")
	if dir == "" || host == "" {
		t.Skip("no real SFTP connection configured")
	}
	file, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := file.Get()
	profiles := append([]config.Connection{defaultConnection(cfg, config.ProtocolSFTP)}, cfg.Connections...)
	var profile config.Connection
	found := false
	for _, p := range profiles {
		if p.Protocol == config.ProtocolSFTP && strings.Contains(p.SFTP.Address, host) {
			profile, found = p, true
			break
		}
	}
	if !found {
		t.Fatalf("no saved SFTP connection matches %q", host)
	}
	remoteDir := os.Getenv("FSYNC_SPEED_REMOTE")
	for _, pair := range cfg.Pairs {
		if remoteDir == "" && pair.Protocol() == config.ProtocolSFTP && pair.ConnectionID == profile.ID {
			remoteDir = pair.Remote
		}
	}
	if remoteDir == "" {
		t.Fatal("no pair uses this connection; set FSYNC_SPEED_REMOTE")
	}
	pass, err := (&App{Dir: dir}).connectionPassword(profile)
	if err != nil || pass == "" {
		t.Fatalf("no saved password for this connection: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	client, err := sshfs.New(ctx, profile.SFTP.Address, profile.SFTP.Username, pass, profile.SFTP.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	// Nothing large goes up unless the server lets the test remove it again.
	probe := client.ProbeUploadResumeIn(remoteDir)
	if !probe.Checked || probe.Leftover != "" {
		t.Fatalf("the server does not let the test create and delete a file in %s (%s, leftover %q); nothing was uploaded", remoteDir, probe.Reason, probe.Leftover)
	}
	t.Logf("connection %s, folder %s, upload resume allowed: %v", profile.SFTP.Address, remoteDir, probe.Allowed)
	return speedLink{client, remoteDir}
}

func speedSizeMiB(fallback int) int64 {
	if n, err := strconv.Atoi(os.Getenv("FSYNC_SPEED_MIB")); err == nil && n > 0 {
		return int64(n)
	}
	return int64(fallback)
}

// sampleRate logs the average rate and the slowest and fastest second of a
// transfer whose progress is read from done. The first two seconds are left
// out of the per-second figures.
func sampleRate(t *testing.T, label string, size int64, done *atomic.Int64, transfer func() error) float64 {
	t.Helper()
	stop := make(chan struct{})
	var seconds []float64
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		last := done.Load()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				now := done.Load()
				seconds = append(seconds, float64(now-last)/(1<<20))
				last = now
			}
		}
	}()
	start := time.Now()
	err := transfer()
	took := time.Since(start)
	close(stop)
	<-finished
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	average := float64(size) / (1 << 20) / took.Seconds()
	text := fmt.Sprintf("%s: %d MiB in %.1f s, average %.1f MiB/s", label, size>>20, took.Seconds(), average)
	if len(seconds) > 4 {
		steady := seconds[2:]
		low, high := steady[0], steady[0]
		for _, s := range steady {
			low, high = min(low, s), max(high, s)
		}
		text += fmt.Sprintf(", slowest second %.1f, fastest second %.1f", low, high)
	}
	t.Log(text)
	return average
}

type countingDiscard struct{ n *atomic.Int64 }

func (c countingDiscard) Write(p []byte) (int, error) {
	c.n.Add(int64(len(p)))
	return len(p), nil
}

// speedRoundTrip uploads size bytes of random data, downloads them again and
// deletes the scratch file.
func speedRoundTrip(t *testing.T, link speedLink, label string, size int64) (up, down float64) {
	t.Helper()
	local := filepath.Join(t.TempDir(), "speedtest.bin")
	f, err := os.Create(local)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := io.CopyN(f, rand.Reader, size); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	name := make([]byte, 6)
	rand.Read(name)
	scratch := path.Join(link.remote, fmt.Sprintf(".fsync-speedtest-%x", name))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	defer func() {
		if err := link.client.Delete(context.Background(), scratch); err != nil {
			t.Errorf("could not delete the scratch file %s on the server: %v", scratch, err)
		} else if _, err := link.client.Stat(context.Background(), scratch); err == nil {
			t.Errorf("the scratch file %s is still on the server", scratch)
		}
	}()
	var sent atomic.Int64
	up = sampleRate(t, label+" upload", size, &sent, func() error {
		_, err := link.client.PutPartial(ctx, scratch, f, size, time.Now(), func(n int64) { sent.Store(n) })
		return err
	})
	var got atomic.Int64
	down = sampleRate(t, label+" download", size, &got, func() error {
		body, _, err := link.client.GetFrom(ctx, scratch, 0)
		if err != nil {
			return err
		}
		defer body.Close()
		n, err := io.Copy(countingDiscard{&got}, body)
		if err == nil && n != size {
			err = fmt.Errorf("got %d of %d bytes", n, size)
		}
		return err
	})
	return up, down
}

func TestRealSFTPSpeed(t *testing.T) {
	link := openSpeedLink(t)
	speedRoundTrip(t, link, "full bandwidth", speedSizeMiB(1024)<<20)
}
