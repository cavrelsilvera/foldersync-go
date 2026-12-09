package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"foldersync/internal/dav"
	"foldersync/internal/remote"
)

const maxFolderNameBytes = 255

// CheckFolderName returns the trimmed name of a new remote folder, or a
// plain-words reason it cannot be used. existing holds the names already
// shown in the folder; the comparison ignores case because many servers do.
func CheckFolderName(name string, existing []string) (string, error) {
	name = strings.TrimSpace(name)
	switch {
	case name == "":
		return "", errors.New("enter a name for the new folder")
	case name == "." || name == "..":
		return "", errors.New("choose a name other than . or ..")
	case strings.ContainsAny(name, `/\`):
		return "", errors.New("a folder name cannot contain / or \\")
	case !utf8.ValidString(name):
		return "", errors.New("the name contains characters that cannot be sent to the server")
	case strings.IndexFunc(name, unicode.IsControl) >= 0:
		return "", errors.New("the name contains a control character")
	case strings.HasPrefix(strings.ToLower(name), internalPrefix):
		return "", fmt.Errorf("names starting with %s are reserved for FolderSync", internalPrefix)
	case len(name) > maxFolderNameBytes:
		return "", fmt.Errorf("the name is too long: keep it under %d bytes", maxFolderNameBytes+1)
	}
	for _, other := range existing {
		if strings.EqualFold(path.Base(other), name) {
			return "", fmt.Errorf("a folder named %s is already here", path.Base(other))
		}
	}
	return name, nil
}

// CreateRemoteFolder makes one folder inside parent on the selected
// connection and returns its full path.
func (a *App) CreateRemoteFolder(ctx context.Context, parent, name, protocol, id string, existing []string) (string, error) {
	name, err := CheckFolderName(name, existing)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c, err := a.client(ctx, a.cfg.Get(), protocol, id)
	if err != nil {
		return "", err
	}
	defer c.Close()
	target := path.Join(path.Clean("/"+parent), name)
	// Mkcol accepts an existing folder, so look first.
	if e, err := c.Stat(ctx, target); err == nil {
		kind := "folder"
		if !e.IsDir {
			kind = "file"
		}
		return "", fmt.Errorf("a %s named %s already exists on the server", kind, name)
	} else if !errors.Is(err, remote.ErrNotFound) {
		return "", folderError(err)
	}
	if err := c.Mkcol(ctx, target); err != nil {
		return "", folderError(err)
	}
	return target, nil
}

func folderError(err error) error {
	var status *dav.StatusError
	var netErr net.Error
	switch {
	case errors.Is(err, remote.ErrNotFound) || errors.As(err, &status) && status.Code == http.StatusConflict:
		return errors.New("this folder no longer exists on the server. Choose Up or Go to refresh the list")
	case errors.Is(err, os.ErrPermission) || errors.As(err, &status) && (status.Code == http.StatusForbidden || status.Code == http.StatusMethodNotAllowed) ||
		strings.Contains(strings.ToLower(err.Error()), "permission denied"):
		return errors.New("the server account does not have permission to create folders here")
	case errors.As(err, &status) && status.Code == http.StatusUnauthorized:
		return errors.New("the server rejected the user name or password. Check the connection")
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) ||
		strings.Contains(strings.ToLower(err.Error()), "connection lost"):
		return errors.New("the connection to the server was lost. Check the connection and try again")
	}
	return fmt.Errorf("the server could not create the folder: %w", err)
}
