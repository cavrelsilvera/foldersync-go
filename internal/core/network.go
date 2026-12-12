package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"foldersync/internal/config"
	"foldersync/internal/localfs"
)

// NetworkInput carries the network folder connection form.
type NetworkInput struct {
	ConnectionID string `json:"connectionId"`
	Name         string `json:"name"`
	Path         string `json:"path"`
}

// NetworkTest is the result of trying a network folder.
type NetworkTest struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
	Detail  string `json:"detail,omitempty"`
}

// networkUnreachable is shown when Windows can't open the share with the
// signed-in user. FolderSync never asks for a share password itself.
const networkUnreachable = "Windows can't open this network folder. Connect to it in File Explorer first (sign in if asked), then try again."

func (a *App) NetworkSettingsFor(id string) (config.NetworkFolder, error) {
	if id == "" {
		id = NewConnectionID
	}
	profile, err := connectionInput(a.cfg.Get(), config.ProtocolNetwork, id)
	if err != nil {
		return config.NetworkFolder{}, err
	}
	return profile.Network, nil
}

func networkClient(profile config.Connection) (*localfs.Client, error) {
	if profile.Network.Path == "" {
		return nil, errors.New("set up the network folder connection first")
	}
	return localfs.New(profile.Network.Path)
}

func (a *App) networkInput(in NetworkInput) (config.Connection, config.NetworkFolder, error) {
	id := in.ConnectionID
	if id == "" {
		id = NewConnectionID
	}
	prior, err := connectionInput(a.cfg.Get(), config.ProtocolNetwork, id)
	if err != nil {
		return prior, config.NetworkFolder{}, err
	}
	root, err := localfs.CheckRoot(in.Path)
	return prior, config.NetworkFolder{Path: root}, err
}

// openNetwork opens the folder and lists it, as a sync would.
func openNetwork(ctx context.Context, folder config.NetworkFolder) error {
	c, err := localfs.New(folder.Path)
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = c.List(ctx, "/")
	return err
}

// describeNetwork explains why a network folder can't be used.
func describeNetwork(err error, root string) string {
	if friendlyErrnoIs(err, errBadNetPath, errBadNetName, errLogonFailure, errAccountRestricted, errSessionConflict, 5) ||
		errors.Is(err, os.ErrPermission) {
		return networkUnreachable
	}
	var rootErr *localfs.RootError
	if errors.As(err, &rootErr) && errors.Is(err, os.ErrNotExist) {
		return fmt.Sprintf("%s doesn't exist or isn't connected. Check the path, or open it once in File Explorer, then try again.", root)
	}
	if text := Describe(err, Where{Local: root}).Text(); text != "" {
		return text
	}
	return err.Error()
}

// TestNetwork opens and lists the folder without saving anything.
func (a *App) TestNetwork(ctx context.Context, in NetworkInput) NetworkTest {
	_, folder, err := a.networkInput(in)
	if err != nil {
		return NetworkTest{Message: err.Error()}
	}
	if err := openNetwork(ctx, folder); err != nil {
		a.Log("", "warn", "network folder test: "+err.Error())
		return NetworkTest{Message: describeNetwork(err, folder.Path), Detail: err.Error()}
	}
	a.Log("", "info", "network folder test: "+folder.Path+" can be opened")
	return NetworkTest{OK: true, Message: "FolderSync can open " + folder.Path + ". Select Save connection to use it for folder pairs."}
}

// SaveNetwork checks the folder, then saves the connection.
func (a *App) SaveNetwork(ctx context.Context, in NetworkInput) (string, error) {
	a.pairEditMu.Lock()
	defer a.pairEditMu.Unlock()
	prior, folder, err := a.networkInput(in)
	if err != nil {
		return "", err
	}
	if err := openNetwork(ctx, folder); err != nil {
		return "", errors.New(describeNetwork(err, folder.Path))
	}
	profile := prior
	profile.Name = in.Name
	profile.Network = folder
	for _, pair := range a.cfg.Get().Pairs {
		if pair.Protocol() == config.ProtocolNetwork && pair.ConnectionID == profile.ID {
			if err := checkNetworkOverlap(profile, pair); err != nil {
				return "", fmt.Errorf("%s: %w", pair.Name, err)
			}
		}
	}
	return a.saveConnection(profile, prior, "")
}

// checkNetworkOverlap refuses a pair whose two sides are the same folder or
// one inside the other: a sync would copy its own files into itself.
func checkNetworkOverlap(profile config.Connection, p config.Pair) error {
	if p.Protocol() != config.ProtocolNetwork || profile.Network.Path == "" {
		return nil
	}
	target := filepath.Join(profile.Network.Path, filepath.FromSlash(strings.TrimPrefix(p.Remote, "/")))
	if foldersOverlap(p.Local, target) {
		return fmt.Errorf("the local folder %s and the network folder %s overlap; choose two folders where neither is inside the other", p.Local, target)
	}
	return nil
}

// foldersOverlap reports whether a and b are the same folder or one contains
// the other, comparing names as the file system does.
func foldersOverlap(a, b string) bool {
	a, b = withoutLongPrefix(a), withoutLongPrefix(b)
	return within(a, b) || within(b, a)
}

// withoutLongPrefix writes \\?\UNC\server\share as \\server\share and
// \\?\C:\x as C:\x, so both spellings compare equal.
func withoutLongPrefix(p string) string {
	if strings.HasPrefix(strings.ToUpper(p), `\\?\UNC\`) {
		return `\\` + p[len(`\\?\UNC\`):]
	}
	if strings.HasPrefix(p, `\\?\`) && len(p) > 5 && p[5] == ':' {
		return p[len(`\\?\`):]
	}
	return p
}
