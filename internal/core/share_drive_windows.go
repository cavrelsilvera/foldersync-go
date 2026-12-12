package core

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

// networkDrive reports whether p is on a mapped network drive such as Z:.
func networkDrive(p string) bool {
	v := filepath.VolumeName(p)
	if len(v) != 2 || v[1] != ':' {
		return false
	}
	root, err := windows.UTF16PtrFromString(v + `\`)
	return err == nil && windows.GetDriveType(root) == windows.DRIVE_REMOTE
}