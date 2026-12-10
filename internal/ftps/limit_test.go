package ftps

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"foldersync/internal/remote"
)

// transferAll runs one upload or download per file on parallel sessions and
// returns how long all of them took together.
func transferAll(t *testing.T, c *Client, files map[string][]byte, upload bool) time.Duration {
	t.Helper()
	ctx := context.Background()
	start := time.Now()
	var wg sync.WaitGroup
	errs := make(chan error, len(files))
	for p, data := range files {
		wg.Go(func() {
			if upload {
				errs <- c.Put(ctx, p, bytes.NewReader(data), int64(len(data)), time.Now())
				return
			}
			body, size, err := c.Get(ctx, p)
			if err != nil {
				errs <- err
				return
			}
			got, err := io.ReadAll(body)
			body.Close()
			if err == nil && (size != int64(len(data)) || !bytes.Equal(got, data)) {
				err = fmt.Errorf("%s: downloaded %d of %d bytes, or other bytes", p, len(got), len(data))
			}
			errs <- err
		})
	}
	wg.Wait()
	took := time.Since(start)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	return took
}

func limitFiles(n, size int) map[string][]byte {
	files := map[string][]byte{}
	for i := range n {
		files[fmt.Sprintf("/f%d.bin", i)] = payload(size)
	}
	return files
}

// The limit covers the whole pool: three sessions at once share one rate
// instead of each getting their own.
func TestLimitIsSharedAcrossSessions(t *testing.T) {
	s := newFakeServer(t)
	c, err := New(context.Background(), s.options())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var up, down remote.Limiter
	up.SetRate(1 << 20)
	down.SetRate(1 << 20)
	c.SetLimiters(&up, &down)

	files := limitFiles(3, 1<<20)
	for name, upload := range map[string]bool{"upload": true, "download": false} {
		took := transferAll(t, c, files, upload)
		rate := 3 / took.Seconds()
		t.Logf("%s: 3 MiB on 3 sessions in %v = %.2f MiB/s", name, took.Round(time.Millisecond), rate)
		if rate < 0.8 || rate > 1.1 {
			t.Errorf("%s ran at %.2f MiB/s with a 1 MiB/s limit", name, rate)
		}
	}
	if c.open < 3 {
		t.Errorf("the transfers used %d sessions, want 3", c.open)
	}
}

// The pacing is in the upload and download paths, not only in the first try:
// a resumed download is paced too.
func TestLimitPacesResumedDownload(t *testing.T) {
	s := newFakeServer(t)
	data := payload(1 << 20)
	s.put("/r.bin", data)
	c, err := New(context.Background(), s.options())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var down remote.Limiter
	down.SetRate(1 << 20)
	c.SetLimiters(nil, &down)
	start := time.Now()
	body, _, err := c.GetFrom(context.Background(), "/r.bin", 512<<10)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(body)
	body.Close()
	took := time.Since(start)
	if err != nil || !bytes.Equal(got, data[512<<10:]) {
		t.Fatalf("resumed download: %d bytes, %v", len(got), err)
	}
	if took < 400*time.Millisecond || took > 800*time.Millisecond {
		t.Errorf("512 KiB at 1 MiB/s took %v", took)
	}
}

// Without limiters, or with a rate of zero, transfers run at full speed.
func TestNoLimitDoesNotSlowTransfers(t *testing.T) {
	s := newFakeServer(t)
	c, err := New(context.Background(), s.options())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	files := limitFiles(3, 1<<20)
	var up, down remote.Limiter
	for _, limiters := range [][2]*remote.Limiter{{nil, nil}, {&up, &down}} {
		c.SetLimiters(limiters[0], limiters[1])
		for _, upload := range []bool{true, false} {
			if took := transferAll(t, c, files, upload); took > time.Second {
				t.Errorf("3 MiB without a limit took %v (upload %v)", took, upload)
			}
		}
	}
}
