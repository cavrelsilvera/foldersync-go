// Package fsx reads file identity and hard link counts.
package fsx

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

func info(path string) (d windows.ByHandleFileInformation, err error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return d, err
	}
	h, err := windows.CreateFile(p, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return d, err
	}
	defer windows.CloseHandle(h)
	err = windows.GetFileInformationByHandle(h, &d)
	return d, err
}

// ID identifies the real file or folder behind a path. "" means unknown.
func ID(path string, fi os.FileInfo) string {
	d, err := info(path)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d:%d", d.VolumeSerialNumber, d.FileIndexHigh, d.FileIndexLow)
}

// Links returns the hard link count of a file.
func Links(path string, fi os.FileInfo) int {
	d, err := info(path)
	if err != nil {
		return 1
	}
	return int(d.NumberOfLinks)
}

// CaseInsensitive reports whether file names differing only by case collide.
const CaseInsensitive = true

// Volume identifies the drive or file system that holds a path. "" = unknown.
func Volume(path string) string {
	d, err := info(path)
	if err != nil {
		return ""
	}
	return fmt.Sprint(d.VolumeSerialNumber)
}

// IsSharingViolation reports whether err means another program holds the file
// open (ERROR_SHARING_VIOLATION 32, ERROR_LOCK_VIOLATION 33).
func IsSharingViolation(err error) bool {
	var en syscall.Errno
	return errors.As(err, &en) && (en == 32 || en == 33)
}
