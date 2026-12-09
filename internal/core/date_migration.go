package core

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/remote"
	"foldersync/internal/sshfs"
)

func canKeepWebDAVDates(old, next config.Pair) bool {
	return old.Protocol() == config.ProtocolWebDAV && next.Protocol() == config.ProtocolSFTP && old.Local == next.Local
}

// keepWebDAVDates runs before committing the new mapping, while this pair is
// suspended. A retry skips dates that have already been applied.
func (a *App) keepWebDAVDates(ctx context.Context, old, next config.Pair) error {
	cfg := a.cfg.Get()
	source, err := a.client(ctx, cfg, old.Protocol(), old.ConnectionID)
	if err != nil {
		return fmt.Errorf("cannot open the old WebDAV connection: %w", err)
	}
	defer source.Close()
	profile, ok := findConnection(cfg, next.Protocol(), next.ConnectionID)
	if !ok {
		return fmt.Errorf("the selected SFTP connection is unavailable")
	}
	target, err := a.sftpClient(ctx, profile)
	if err != nil {
		return fmt.Errorf("cannot open the new SFTP connection: %w", err)
	}
	defer target.Close()
	oldScan, err := scanDateMigrationRoot(ctx, source, old.Remote)
	if err != nil {
		return fmt.Errorf("cannot read WebDAV dates: %w", err)
	}
	newScan, err := scanDateMigrationRoot(ctx, target, next.Remote)
	if err != nil {
		return fmt.Errorf("cannot read the SFTP folder: %w", err)
	}
	var updated, already, noDate, unmatched int
	for _, rel := range slices.Sorted(maps.Keys(oldScan.items)) {
		if err := ctx.Err(); err != nil {
			return err
		}
		original := oldScan.items[rel]
		if original.IsDir {
			continue
		}
		if !original.HasSavedDate {
			noDate++
			continue
		}
		current, exists := newScan.items[rel]
		switch {
		case !exists || current.IsDir || original.Size != current.Size:
			unmatched++
		case current.Mtime.Equal(original.Mtime.Truncate(time.Second)):
			already++
		default:
			changed, err := migrateWebDAVDate(ctx, source, target, path.Join(old.Remote, rel), path.Join(next.Remote, rel), original, current)
			if err != nil {
				message := fmt.Errorf("date migration stopped at %s after updating %d files: %w", rel, updated, err)
				a.Log(old.Name, "error", message.Error())
				return message
			}
			if changed {
				updated++
			} else {
				unmatched++
			}
		}
	}
	a.Log(old.Name, "info", fmt.Sprintf("WebDAV dates: %d updated over SFTP, %d already set, %d without a valid saved date, %d without matching files", updated, already, noDate, unmatched))
	return nil
}

func scanDateMigrationRoot(ctx context.Context, c remote.Client, root string) (*remoteScan, error) {
	entry, err := c.Stat(ctx, root)
	if err != nil {
		return nil, err
	}
	if !entry.IsDir || entry.Unsupported {
		return nil, fmt.Errorf("%s must be a folder", root)
	}
	return scanRemote(ctx, c, root, nil)
}

func migrateWebDAVDate(ctx context.Context, source remote.Client, target *sshfs.Client, oldPath, newPath string, original, current ritem) (bool, error) {
	webFile, webSize, err := source.Get(ctx, oldPath)
	if err != nil {
		return false, err
	}
	defer webFile.Close()
	sftpFile, sftpSize, err := target.Get(ctx, newPath)
	if err != nil {
		return false, err
	}
	defer sftpFile.Close()
	if sftpSize != current.Size || (webSize >= 0 && webSize != original.Size) {
		return false, nil
	}
	same, err := sameBytes(webFile, sftpFile)
	if err != nil || !same {
		return false, err
	}
	fresh, err := source.Stat(ctx, oldPath)
	if err != nil {
		return false, err
	}
	if item := ritemOf(fresh); !item.HasSavedDate || item.Size != original.Size || item.Ver != original.Ver || !item.Mtime.Equal(original.Mtime) {
		return false, nil
	}
	return target.SetExistingModifiedDate(ctx, newPath, current.Size, current.Mtime, original.Mtime)
}
