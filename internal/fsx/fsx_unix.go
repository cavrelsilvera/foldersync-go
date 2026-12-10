//go:build !windows

// Package fsx reads file identity and hard link counts.
package fsx

import (
	"fmt"
	"os"
	"syscall"
)

// ID identifies the real file or folder behind a path. "" means unknown.
func ID(path string, fi os.FileInfo) string {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return fmt.Sprintf("%d:%d", uint64(st.Dev), uint64(st.Ino))
	}
	return ""
}

// Links returns the hard link count of a file.
func Links(path string, fi os.FileInfo) int {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int(st.Nlink)
	}
	return 1
}

// CaseInsensitive reports whether file names differing only by case collide.
const CaseInsensitive = false

// Volume identifies the drive or file system that holds a path. "" = unknown.
func Volume(path string) string {
	if fi, err := os.Stat(path); err == nil {
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			return fmt.Sprint(uint64(st.Dev))
		}
	}
	return ""
}

// IsSharingViolation reports whether err means another program holds the file.
// Only Windows has that state.
func IsSharingViolation(err error) bool { return false }

// OpenSource opens a file to send it. Unix has no sharing modes, so a file
// still being written is caught when it changes during the transfer.
func OpenSource(path string) (*os.File, error) { return os.Open(path) }
