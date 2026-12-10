package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// LocalMissingError means a pair's local folder does not exist yet. The
// person can choose to create it.
type LocalMissingError struct{ Path string }

func (e *LocalMissingError) Error() string {
	return fmt.Sprintf("the local folder %s does not exist", e.Path)
}

// CreateLocalFolder creates exactly the folder a pair names, with any
// missing parent folders, and nothing else.
func CreateLocalFolder(dir string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("local folder must be an absolute path")
	}
	return os.MkdirAll(filepath.Clean(dir), 0o755)
}
