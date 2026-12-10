package ftps

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"foldersync/internal/dav"
	"foldersync/internal/remote"
)

func TestAddress(t *testing.T) {
	for raw, want := range map[string]string{
		"ftp.example.com":           "ftp.example.com:21",
		"FTP.example.com:2121":      "ftp.example.com:2121",
		"ftp://ftp.example.com/":    "ftp.example.com:21",
		"ftpes://ftp.example.com":   "ftp.example.com:21",
		"10.0.0.5":                  "10.0.0.5:21",
		"ftp://ftp.example.com:990": "ftp.example.com:990",
	} {
		got, err := Address(raw)
		if err != nil || got != want {
			t.Errorf("Address(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "sftp://host", "ftp://user@host", "ftp://host/folder", "host:0", "host:70000"} {
		if _, err := Address(raw); err == nil {
			t.Errorf("Address(%q) accepted", raw)
		}
	}
}

// testServer reads FTPS_TEST=host:port,user,password,pin. It points at a
// scratch folder on a real FTPS server; the tests create and remove files there.
func testServer(t *testing.T) Options {
	raw := os.Getenv("FTPS_TEST")
	if raw == "" {
		t.Skip("set FTPS_TEST=host:port,user,password,sha256pin to run against an FTPS server")
	}
	f := strings.Split(raw, ",")
	if len(f) < 3 {
		t.Fatal("FTPS_TEST needs host:port,user,password[,pin]")
	}
	o := Options{Address: f[0], User: f[1], Password: f[2]}
	if len(f) > 3 {
		o.TLS = dav.TLSOptions{Pin: f[3]}
	}
	return o
}

func scratch(t *testing.T, c *Client) string {
	b := make([]byte, 4)
	rand.Read(b)
	dir := fmt.Sprintf("/fsync-test-%x", b)
	ctx := context.Background()
	if err := c.MkcolAll(ctx, dir+"/sub"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeAll(c, dir) })
	return dir
}

func removeAll(c *Client, dir string) {
	ctx := context.Background()
	entries, _ := c.List(ctx, dir)
	for _, e := range entries {
		if e.IsDir {
			removeAll(c, e.Path)
		} else {
			c.Delete(ctx, e.Path)
		}
	}
	c.Delete(ctx, dir)
}

func payload(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func TestServerOperations(t *testing.T) {
	for _, mode := range []string{"MLSD", "LIST"} {
		t.Run(mode, func(t *testing.T) {
			o := testServer(t)
			o.noMLSD = mode == "LIST"
			ctx := context.Background()
			c, err := New(ctx, o)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if got := c.Features().MLSD; got != (mode == "MLSD") {
				t.Fatalf("MLSD = %v", got)
			}
			dir := scratch(t, c)
			data := payload(3<<20 + 17)
			date := time.Date(2021, 3, 4, 5, 6, 7, 0, time.UTC)

			tmp := path.Join(dir, ".fsync-tmp")
			if err := c.Put(ctx, tmp, bytes.NewReader(data), int64(len(data)), date); err != nil {
				t.Fatal(err)
			}
			st, err := c.Stat(ctx, tmp)
			if err != nil || st.Size != int64(len(data)) || st.IsDir {
				t.Fatalf("Stat = %+v, %v", st, err)
			}
			if c.Features().SetTime && !st.ModTime.Equal(date) {
				t.Fatalf("date %v, want %v", st.ModTime, date)
			}
			final := path.Join(dir, "a file.bin")
			if err := c.MoveNew(ctx, tmp, final); err != nil {
				t.Fatal(err)
			}
			list, err := c.List(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			names := map[string]remote.Entry{}
			for _, e := range list {
				names[e.Name] = e
			}
			if len(names) != 2 || !names["sub"].IsDir || names["a file.bin"].Version() != (remote.Entry{Size: st.Size, ModTime: st.ModTime}).Version() {
				t.Fatalf("listing %+v", list)
			}
			// Stat and List must agree, or the engine sees a change that did not happen.
			if s, _ := c.Stat(ctx, final); s.Version() != names["a file.bin"].Version() {
				t.Fatalf("Stat %v vs List %v", s.Version(), names["a file.bin"].Version())
			}

			// Hidden partials are listed, so abandoned ones can be removed.
			partial := path.Join(dir, ".fsync-resume-x")
			if err := c.Put(ctx, partial, bytes.NewReader(data[:1<<20]), 1<<20, date); err != nil {
				t.Fatal(err)
			}
			list, _ = c.List(ctx, dir)
			if !slicesHas(list, ".fsync-resume-x") {
				t.Fatalf("hidden partial missing from listing %+v", list)
			}
			var reported []int64
			start, err := c.PutPartial(ctx, partial, bytes.NewReader(data), int64(len(data)), date, func(n int64) { reported = append(reported, n) })
			if err != nil {
				t.Fatal(err)
			}
			if start != 1<<20 || reported[0] != 1<<20 || reported[len(reported)-1] != int64(len(data)) {
				t.Fatalf("resume started at %d, reports %v…%v", start, reported[0], reported[len(reported)-1])
			}
			body, size, err := c.GetFrom(ctx, partial, 1000)
			if err != nil || size != int64(len(data)) {
				t.Fatal(size, err)
			}
			got, err := io.ReadAll(io.LimitReader(body, size-1000))
			if err != nil || body.Close() != nil || !bytes.Equal(got, data[1000:]) {
				t.Fatalf("download from offset: %d bytes, %v", len(got), err)
			}

			// Move replaces an existing file.
			if err := c.Move(ctx, partial, final); err != nil {
				t.Fatal(err)
			}
			if err := c.MoveNew(ctx, final, path.Join(dir, "sub")); err == nil {
				t.Fatal("MoveNew replaced an existing folder")
			}
			if _, err := c.Stat(ctx, path.Join(dir, "missing")); !errors.Is(err, remote.ErrNotFound) {
				t.Fatalf("missing file: %v", err)
			}

			// Parallel transfers share the pool.
			var wg sync.WaitGroup
			errs := make(chan error, 24)
			for i := range 12 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					p := path.Join(dir, "sub", fmt.Sprintf("f%d", i))
					errs <- c.Put(ctx, p, bytes.NewReader(data[:64<<10]), 64<<10, date)
					body, _, err := c.Get(ctx, p)
					if err == nil {
						_, err = io.Copy(io.Discard, body)
						err = errors.Join(err, body.Close())
					}
					errs <- err
				}()
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := c.Delete(ctx, final); err != nil {
				t.Fatal(err)
			}
			if err := c.Delete(ctx, final); err != nil {
				t.Fatalf("deleting a missing file: %v", err)
			}
		})
	}
}

func slicesHas(list []remote.Entry, name string) bool {
	for _, e := range list {
		if e.Name == name {
			return true
		}
	}
	return false
}

func TestCanceledUploadKeepsPool(t *testing.T) {
	o := testServer(t)
	c, err := New(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	dir := scratch(t, c)
	ctx, cancel := context.WithCancel(context.Background())
	r := &slowReader{cancel: cancel}
	_, err = c.PutPartial(ctx, path.Join(dir, "p"), r, 10<<20, time.Now(), nil)
	if err == nil {
		t.Fatal("canceled upload succeeded")
	}
	if _, err := c.Stat(context.Background(), dir); err != nil {
		t.Fatalf("pool unusable after cancel: %v", err)
	}
}

type slowReader struct {
	n      int
	cancel func()
}

func (r *slowReader) Read(p []byte) (int, error) {
	r.n += len(p)
	if r.n > 1<<20 {
		r.cancel()
	}
	return len(p), nil
}

func (r *slowReader) Seek(int64, int) (int64, error) { return 0, nil }
