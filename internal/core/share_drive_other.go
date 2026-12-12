//go:build !windows

package core

// networkDrive reports whether p is on a mapped network drive. Only Windows
// has drive letters; a mounted share is an ordinary path elsewhere.
func networkDrive(p string) bool { return false }