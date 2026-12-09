package core

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"foldersync/internal/config"
)

// uncPath reaches a local temp folder through the C$ share of this machine,
// or skips when the share is not available.
func uncPath(t *testing.T, dir string) string {
	t.Helper()
	abs, _ := filepath.Abs(dir)
	if len(abs) < 3 || abs[1] != ':' {
		t.Skip("not a drive path")
	}
	unc := `\\localhost\` + strings.ToUpper(abs[:1]) + `$` + abs[2:]
	if _, err := os.Stat(unc); err != nil {
		t.Skipf("the administrative share is not available: %v", err)
	}
	return unc
}

// A pair whose local folder is a network path syncs like a drive folder:
// uploads, downloads, dates, deletions to trash and conflicts.
func TestNetworkShareAsLocalFolder(t *testing.T) {
	e := newEnv(t)
	e.local = uncPath(t, e.local)
	e.pair.Local = e.local
	e.pair.Direction = config.DirTwoWay
	if err := e.pair.Normalize(); err != nil {
		t.Fatal(err)
	}
	if e.pair.Local != e.local {
		t.Fatalf("Normalize changed the network path to %q", e.pair.Local)
	}
	e.write(e.locPath("up/a.txt"), "from the share")
	e.write(e.nasPath("down/b.txt"), "from the server")
	got := e.sync()
	if got.Uploaded != 1 || got.Downloaded != 1 {
		t.Fatalf("summary = %+v\nlogs: %v", got, e.logs)
	}
	e.want(e.nasPath("up/a.txt"), "from the share")
	e.want(e.locPath("down/b.txt"), "from the server")
	src, _ := os.Stat(e.nasPath("down/b.txt"))
	dst, _ := os.Stat(e.locPath("down/b.txt"))
	if !dst.ModTime().Truncate(time.Second).Equal(src.ModTime().Truncate(time.Second)) {
		t.Errorf("download date %v, want %v", dst.ModTime(), src.ModTime())
	}
	// Edit, then delete on the server: the share copy goes to trash.
	e.write(e.locPath("up/a.txt"), "edited on the share")
	if got := e.sync(); got.Uploaded != 1 {
		t.Fatalf("edit not uploaded: %+v", got)
	}
	os.Remove(e.nasPath("down/b.txt"))
	if _, err := e.syncErr(true); err != nil {
		t.Fatal(err)
	}
	if exists(e.locPath("down/b.txt")) {
		t.Fatal("a server deletion did not reach the share")
	}
	if len(glob(t, filepath.Join(e.local, ".fsync-trash", "*", "down", "b.txt"))) == 0 {
		t.Errorf("deleted file not in the share's trash; logs: %v", e.logs)
	}
}

// An unreachable share stops the sync with a clear error and changes nothing.
func TestUnreachableShareIsNotAnEmptyFolder(t *testing.T) {
	e := newEnv(t)
	e.write(e.locPath("keep.txt"), "x")
	e.pair.OneWayMode = config.ModeMirror
	e.pair.Direction = config.DirDownload
	e.write(e.nasPath("keep.txt"), "x")
	e.pair.Local = `\\fsync-no-such-host.invalid\share\folder`
	_, err := e.syncErr(true)
	if err == nil {
		t.Fatal("a sync with an unreachable share succeeded")
	}
	text := Describe(err, Where{Local: e.pair.Local, Remote: e.pair.Remote}).Text()
	if !strings.Contains(text, `can't reach the network folder \\fsync-no-such-host.invalid\share`) {
		t.Errorf("message = %q", text)
	}
	f, _ := describeShareError(&os.PathError{Op: "open", Path: `\\pc\D$\x`, Err: syscall.Errno(5)}, `\\pc\D$\x`)
	if !strings.Contains(f.Text(), "administrator") {
		t.Errorf("admin share message = %q", f.Text())
	}
	e.want(e.nasPath("keep.txt"), "x")
}
