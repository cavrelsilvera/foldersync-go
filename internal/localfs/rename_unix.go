//go:build !windows

package localfs

import (
	"errors"
	"io/fs"
	"os"
)

// renameChecked refuses an existing target, then renames. Another program
// could create the target in between; the engine's temp names make that rare.
func renameChecked(from, to string) error {
	if _, err := os.Lstat(to); err == nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: fs.ErrExist}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Rename(from, to)
}
