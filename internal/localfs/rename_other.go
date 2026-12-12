//go:build !windows && !linux

package localfs

func renameNoReplace(from, to string) error { return renameChecked(from, to) }
