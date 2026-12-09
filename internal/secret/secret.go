// Package secret stores the server password in the data folder.
// Windows protects it with DPAPI for the account that runs the engine.
// Linux stores it in a file that only the owner can read.
package secret

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
)

func file(dir string) string { return filepath.Join(dir, "credentials.bin") }

func Save(dir, password string) error { return save(file(dir), password) }

func sftpFile(dir, scope string) string {
	id := sha256.Sum256([]byte(scope))
	return filepath.Join(dir, "sftp-"+hex.EncodeToString(id[:])+".bin")
}

func SaveSFTP(dir, scope, password string) error {
	return save(sftpFile(dir, scope), password)
}

func profileFile(dir, scope string) string {
	id := sha256.Sum256([]byte(scope))
	return filepath.Join(dir, "connection-"+hex.EncodeToString(id[:])+".bin")
}

func SaveConnection(dir, scope, password string) error {
	return save(profileFile(dir, scope), password)
}

func LoadConnection(dir, scope string) (string, error) {
	return load(profileFile(dir, scope))
}

func save(file, password string) error {
	if password == "" {
		err := os.Remove(file)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	b, err := protect([]byte(password))
	if err != nil {
		return err
	}
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

// Load returns "" when no password is stored.
func Load(dir string) (string, error) { return load(file(dir)) }

func LoadSFTP(dir, scope string) (string, error) {
	return load(sftpFile(dir, scope))
}

func load(file string) (string, error) {
	b, err := os.ReadFile(file)
	if os.IsNotExist(err) || (err == nil && len(b) == 0) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	p, err := unprotect(b)
	return string(p), err
}
