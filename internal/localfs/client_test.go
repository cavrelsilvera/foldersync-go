package localfs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"foldersync/internal/remote"
)

func newClient(t *testing.T) (*Client, string) {
	t.Helper()
	root := t.TempDir()
	c, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	return c, root
}

func TestPutGetListStat(t *testing.T) {
	c, root := newClient(t)
	ctx := context.Background()
	if err := c.MkcolAll(ctx, "/photos/2024"); err != nil {
		t.Fatal(err)
	}
	date := time.Date(2024, 5, 6, 7, 8, 9, 123456700, time.UTC)
	if err := c.Put(ctx, "/photos/2024/a.jpg", strings.NewReader("hello"), 5, date); err != nil {
		t.Fatal(err)
	}
	if err := c.Put(ctx, "/photos/2024/a.jpg", strings.NewReader("again"), 5, date); err == nil {
		t.Error("Put replaced an existing file")
	}
	got, err := os.ReadFile(filepath.Join(root, "photos", "2024", "a.jpg"))
	if err != nil || string(got) != "hello" {
		t.Fatalf("file = %q, %v", got, err)
	}
	e, err := c.Stat(ctx, "/photos/2024/a.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if e.IsDir || e.Size != 5 || !e.ModTime.Equal(date) || e.Name != "a.jpg" || e.Path != "/photos/2024/a.jpg" {
		t.Errorf("stat = %+v", e)
	}
	r, size, err := c.Get(ctx, "/photos/2024/a.jpg")
	if err != nil || size != 5 {
		t.Fatal(size, err)
	}
	b, _ := io.ReadAll(r)
	r.Close()
	if string(b) != "hello" {
		t.Errorf("get = %q", b)
	}
	list, err := c.List(ctx, "/photos")
	if err != nil || len(list) != 1 || !list[0].IsDir || list[0].Path != "/photos/2024" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if _, err := c.Stat(ctx, "/nothing.txt"); !errors.Is(err, remote.ErrNotFound) {
		t.Errorf("missing file = %v, want not found", err)
	}
}

// A changed date or size gives a new version, even within the same second.
func TestVersionFollowsSizeAndDate(t *testing.T) {
	c, _ := newClient(t)
	ctx := context.Background()
	date := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	c.Put(ctx, "/a", strings.NewReader("x"), 1, date)
	c.Put(ctx, "/b", strings.NewReader("x"), 1, date.Add(500*time.Millisecond))
	a, _ := c.Stat(ctx, "/a")
	b, _ := c.Stat(ctx, "/b")
	if a.Version() == b.Version() {
		t.Errorf("versions match: %s", a.Version())
	}
}

func TestShortWriteIsRemoved(t *testing.T) {
	c, root := newClient(t)
	if err := c.Put(context.Background(), "/a", strings.NewReader("abc"), 10, time.Time{}); err == nil {
		t.Fatal("a short upload succeeded")
	}
	if _, err := os.Stat(filepath.Join(root, "a")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("short upload left a file: %v", err)
	}
}

func TestMoveAndMoveNew(t *testing.T) {
	c, root := newClient(t)
	ctx := context.Background()
	c.Put(ctx, "/a", bytes.NewReader([]byte("a")), 1, time.Time{})
	c.Put(ctx, "/b", bytes.NewReader([]byte("b")), 1, time.Time{})
	if err := c.MoveNew(ctx, "/a", "/b"); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("MoveNew over a file = %v, want exists", err)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "b")); string(got) != "b" {
		t.Fatalf("MoveNew replaced the target: %q", got)
	}
	if err := c.MoveNew(ctx, "/a", "/c"); err != nil {
		t.Fatal(err)
	}
	if err := c.Move(ctx, "/c", "/b"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "b")); string(got) != "a" {
		t.Fatalf("Move did not replace: %q", got)
	}
	if err := c.Move(ctx, "/b", "/"); err == nil {
		t.Error("moved a file onto the root")
	}
}

func TestDelete(t *testing.T) {
	c, root := newClient(t)
	ctx := context.Background()
	c.MkcolAll(ctx, "/d")
	c.Put(ctx, "/d/f", strings.NewReader("x"), 1, time.Time{})
	if err := c.Delete(ctx, "/d"); err == nil {
		t.Error("deleted a folder that still has files")
	}
	if err := c.Delete(ctx, "/d/f"); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, "/d"); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, "/d"); err != nil {
		t.Errorf("deleting a missing folder = %v", err)
	}
	if err := c.Delete(ctx, "/"); err == nil {
		t.Error("deleted the root")
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatal(err)
	}
}

// No server path reaches outside the connection's folder.
func TestEscapesAreRefused(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "share")
	os.Mkdir(root, 0o755)
	os.WriteFile(filepath.Join(parent, "secret.txt"), []byte("s"), 0o644)
	c, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	bad := []string{"/../secret.txt", "/a/../../secret.txt", "../secret.txt", "/a/.."}
	if runtime.GOOS == "windows" {
		bad = append(bad, `/..\secret.txt`, `/C:\Windows`, `/C:`, `/\\server\share`, "/CON", "/nul.txt", "/COM1", "/a:stream", "/trailing.", "/space ")
	}
	for _, p := range bad {
		if _, err := c.Stat(ctx, p); err == nil || errors.Is(err, remote.ErrNotFound) {
			t.Errorf("Stat(%q) = %v, want a refusal", p, err)
		}
		if err := c.Put(ctx, p, strings.NewReader("x"), 1, time.Time{}); err == nil {
			t.Errorf("Put(%q) succeeded", p)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(parent, "secret.txt")); string(got) != "s" {
		t.Fatal("a file outside the root changed")
	}
}

// An offline share is an error, never an empty folder or a missing file.
func TestMissingRoot(t *testing.T) {
	if _, err := New(filepath.Join(t.TempDir(), "offline")); err == nil {
		t.Fatal("New accepted a missing folder")
	}
	parent := t.TempDir()
	root := filepath.Join(parent, "share")
	os.Mkdir(root, 0o755)
	c, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(root) // the share goes offline
	ctx := context.Background()
	var rootErr *RootError
	if _, err := c.List(ctx, "/"); !errors.As(err, &rootErr) || errors.Is(err, remote.ErrNotFound) {
		t.Errorf("List = %v, want RootError", err)
	}
	if _, err := c.Stat(ctx, "/sub"); !errors.As(err, &rootErr) || errors.Is(err, remote.ErrNotFound) {
		t.Errorf("Stat = %v, want RootError", err)
	}
	if err := c.MkcolAll(ctx, "/sub"); !errors.As(err, &rootErr) {
		t.Errorf("MkcolAll = %v, want RootError", err)
	}
	if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("MkcolAll recreated the missing root")
	}
	if err := c.Delete(ctx, "/x"); !errors.As(err, &rootErr) {
		t.Errorf("Delete = %v, want RootError", err)
	}
	file := filepath.Join(parent, "file")
	os.WriteFile(file, nil, 0o644)
	if _, err := New(file); err == nil {
		t.Error("New accepted a file")
	}
}

func TestCheckRoot(t *testing.T) {
	for _, bad := range []string{"", "  ", "relative/folder"} {
		if _, err := CheckRoot(bad); err == nil {
			t.Errorf("CheckRoot(%q) accepted", bad)
		}
	}
	if runtime.GOOS == "windows" {
		for in, want := range map[string]string{
			`\\nas\share\folder\`:       `\\nas\share\folder`,
			`//nas/share/folder`:        `\\nas\share\folder`,
			`\\?\UNC\nas\share\folder\`: `\\?\UNC\nas\share\folder`,
			`Z:\backup\`:                `Z:\backup`,
		} {
			if got, err := CheckRoot(in); err != nil || got != want {
				t.Errorf("CheckRoot(%q) = %q, %v; want %q", in, got, err, want)
			}
		}
		if _, err := CheckRoot(`\share\folder`); err == nil {
			t.Error(`CheckRoot accepted \share\folder without a server`)
		}
	}
}
