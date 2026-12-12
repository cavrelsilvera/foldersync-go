// Package localfs reaches a "server" that is a folder the computer can open
// directly: a network share (\\server\share\folder), a mapped network drive,
// or on Linux a mounted share. It uses ordinary file calls with the signed-in
// user's access only, so it never asks for or stores a password.
package localfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"foldersync/internal/remote"
)

// Client maps server paths such as /photos/2024 to folders under Root.
type Client struct {
	root string
}

// RootError means the connection's folder itself cannot be opened: the share
// is offline, the drive is not mapped, or access is denied. It is never a
// "not found" for the engine, so a missing root can't read as an empty folder.
type RootError struct {
	Root string
	Err  error
}

func (e *RootError) Error() string {
	return fmt.Sprintf("the network folder %s is not available: %v", e.Root, e.Err)
}

func (e *RootError) Unwrap() error { return e.Err }

// CheckRoot cleans a connection folder and rejects paths that are not absolute.
func CheckRoot(root string) (string, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return "", errors.New("enter the network folder, such as \\\\server\\share\\folder")
	}
	if !filepath.IsAbs(root) {
		return "", errors.New("the network folder must be a full path, such as \\\\server\\share\\folder or Z:\\folder")
	}
	return filepath.Clean(root), nil
}

// New opens the folder root. It fails when the folder can't be reached.
func New(root string) (*Client, error) {
	root, err := CheckRoot(root)
	if err != nil {
		return nil, err
	}
	c := &Client{root: root}
	if err := c.rootReady(); err != nil {
		return nil, err
	}
	return c, nil
}

// Root is the folder the connection maps / to.
func (c *Client) Root() string { return c.root }

func (c *Client) rootReady() error {
	fi, err := os.Stat(c.root)
	if err != nil {
		return &RootError{c.root, err}
	}
	if !fi.IsDir() {
		return &RootError{c.root, errors.New("it is a file, not a folder")}
	}
	return nil
}

func (c *Client) Close() {}

// abs maps a server path under the root. Names that would leave the root or
// that the file system would read differently are refused.
func (c *Client) abs(p string) (string, error) {
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	for _, part := range strings.Split(p[1:], "/") {
		if part == ".." {
			return "", fmt.Errorf("the path %s leaves the network folder", p)
		}
	}
	clean := path.Clean(p)
	if clean == "/" {
		return c.root, nil
	}
	for _, part := range strings.Split(clean[1:], "/") {
		if !SafeName(part) {
			return "", fmt.Errorf("%q is not a usable name in the network folder", part)
		}
	}
	return filepath.Join(c.root, filepath.FromSlash(clean)), nil
}

var reserved = map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true, "CONIN$": true, "CONOUT$": true}

// SafeName reports whether name is one plain file or folder name.
func SafeName(name string) bool {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return false
	}
	if runtime.GOOS != "windows" {
		return true
	}
	if strings.ContainsAny(name, `\:*?"<>|`) || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return false
	}
	for _, r := range name {
		if r < 32 {
			return false
		}
	}
	stem := strings.ToUpper(strings.TrimRight(strings.SplitN(name, ".", 2)[0], " "))
	if reserved[stem] {
		return false
	}
	if len(stem) == 4 && (strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")) && stem[3] >= '0' && stem[3] <= '9' {
		return false
	}
	return true
}

// fail turns a file error into the engine's terms. "Not found" counts only
// while the root itself is still there.
func (c *Client) fail(p string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		if rootErr := c.rootReady(); rootErr != nil {
			return rootErr
		}
		return fmt.Errorf("%s: %w", p, remote.ErrNotFound)
	}
	return err
}

func entry(p string, fi fs.FileInfo) remote.Entry {
	e := remote.Entry{Path: p, Name: path.Base(p), IsDir: fi.IsDir(), ModTime: fi.ModTime()}
	switch {
	case fi.IsDir():
	case fi.Mode().IsRegular():
		e.Size = fi.Size()
		// Size and date to the nanosecond, since a share reports full precision.
		e.ETag = fmt.Sprintf("%d-%d", fi.Size(), fi.ModTime().UnixNano())
	default:
		e.Unsupported = true // links, devices
	}
	return e
}

func (c *Client) List(ctx context.Context, p string) ([]remote.Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := c.abs(p)
	if err != nil {
		return nil, err
	}
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, c.fail(p, err)
	}
	base := path.Clean("/" + p)
	out := make([]remote.Entry, 0, len(des))
	for _, de := range des {
		fi, err := de.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue // removed while listing
		}
		if err != nil {
			return nil, c.fail(p, err)
		}
		out = append(out, entry(path.Join(base, de.Name()), fi))
	}
	return out, nil
}

func (c *Client) Stat(ctx context.Context, p string) (remote.Entry, error) {
	if err := ctx.Err(); err != nil {
		return remote.Entry{}, err
	}
	abs, err := c.abs(p)
	if err != nil {
		return remote.Entry{}, err
	}
	fi, err := os.Lstat(abs)
	if err != nil {
		return remote.Entry{}, c.fail(p, err)
	}
	return entry(path.Clean("/"+p), fi), nil
}

// Put writes a new file. Like SFTP it never replaces one: the engine writes
// to a temporary name and moves it into place.
func (c *Client) Put(ctx context.Context, p string, source io.Reader, size int64, date time.Time) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	abs, err := c.abs(p)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(abs, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return c.fail(p, err)
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(abs)
		}
	}()
	written, err := io.Copy(f, contextReader{ctx, source})
	if err != nil {
		return err
	}
	if size >= 0 && written != size {
		return fmt.Errorf("wrote %d of %d bytes to %s", written, size, p)
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if !date.IsZero() {
		if err := os.Chtimes(abs, date, date); err != nil {
			return err
		}
	}
	return nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(b)
}

func (c *Client) Get(ctx context.Context, p string) (io.ReadCloser, int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	abs, err := c.abs(p)
	if err != nil {
		return nil, 0, err
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil, 0, c.fail(p, err)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, c.fail(p, err)
	}
	if fi.IsDir() {
		f.Close()
		return nil, 0, fmt.Errorf("%s is a folder, not a file", p)
	}
	return f, fi.Size(), nil
}

func (c *Client) Mkcol(ctx context.Context, p string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	abs, err := c.abs(p)
	if err != nil {
		return err
	}
	if err := os.Mkdir(abs, 0o755); err != nil {
		if fi, statErr := os.Stat(abs); statErr == nil && fi.IsDir() {
			return nil
		}
		return c.fail(p, err)
	}
	return nil
}

// MkcolAll creates a folder and its missing parents, but never the root:
// an offline share must not be recreated as a local folder.
func (c *Client) MkcolAll(ctx context.Context, p string) error {
	if err := c.rootReady(); err != nil {
		return err
	}
	p = path.Clean("/" + p)
	if p == "/" {
		return nil
	}
	fi, err := c.Stat(ctx, p)
	if err == nil {
		if !fi.IsDir {
			return fmt.Errorf("%s is a file in the network folder, not a folder", p)
		}
		return nil
	}
	if !errors.Is(err, remote.ErrNotFound) {
		return err
	}
	if err := c.MkcolAll(ctx, path.Dir(p)); err != nil {
		return err
	}
	return c.Mkcol(ctx, p)
}

// Move renames src to dst and replaces a file already at dst.
func (c *Client) Move(ctx context.Context, src, dst string) error {
	from, to, err := c.pair(ctx, src, dst)
	if err != nil {
		return err
	}
	return c.fail(src, os.Rename(from, to))
}

// MoveNew renames src to dst and fails if dst already exists.
func (c *Client) MoveNew(ctx context.Context, src, dst string) error {
	from, to, err := c.pair(ctx, src, dst)
	if err != nil {
		return err
	}
	if err := renameNoReplace(from, to); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%s already exists in the network folder: %w", dst, fs.ErrExist)
		}
		return c.fail(src, err)
	}
	return nil
}

func (c *Client) pair(ctx context.Context, src, dst string) (string, string, error) {
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	from, err := c.abs(src)
	if err != nil {
		return "", "", err
	}
	to, err := c.abs(dst)
	if err != nil {
		return "", "", err
	}
	if from == c.root || to == c.root {
		return "", "", errors.New("the network folder itself can't be moved")
	}
	return from, to, nil
}

// Delete removes a file or an empty folder. A missing item is not an error.
func (c *Client) Delete(ctx context.Context, p string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	abs, err := c.abs(p)
	if err != nil {
		return err
	}
	if abs == c.root {
		return errors.New("the network folder itself can't be deleted")
	}
	err = c.fail(p, os.Remove(abs))
	if errors.Is(err, remote.ErrNotFound) {
		return nil
	}
	return err
}
