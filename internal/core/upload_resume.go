package core

import (
	"fmt"

	"foldersync/internal/config"
	"foldersync/internal/remote"
	"foldersync/internal/sshfs"
)

// runOptions carries connection settings that a run reads and may update.
type runOptions struct {
	noUploadResume      bool
	uploadResumeRefused func()
	join                <-chan struct{} // local changes settled during the run
	limitKBps           int             // the connection's bandwidth limit; 0 = none
}

// ResetUploadResume lets uploads to an SFTP connection resume partial files again.
func (a *App) ResetUploadResume(id string) error {
	a.mu.Lock()
	delete(a.probed, id)
	a.mu.Unlock()
	return a.setNoUploadResume(id, false)
}

func (a *App) setNoUploadResume(id string, on bool) error {
	return a.cfg.Update(func(cfg *config.Config) error {
		if id == "" {
			cfg.SFTP.NoUploadResume = on
			return nil
		}
		for i := range cfg.Connections {
			if cfg.Connections[i].ID == id && cfg.Connections[i].Protocol == config.ProtocolSFTP {
				cfg.Connections[i].SFTP.NoUploadResume = on
			}
		}
		return nil
	})
}

func (a *App) runOptions(cfg config.Config, pair config.Pair) runOptions {
	profile, ok := findConnection(cfg, pair.Protocol(), pair.ConnectionID)
	if !ok || pair.Protocol() != config.ProtocolSFTP {
		return runOptions{}
	}
	return runOptions{noUploadResume: profile.SFTP.NoUploadResume, uploadResumeRefused: func() {
		if err := a.setNoUploadResume(pair.ConnectionID, true); err != nil {
			a.Log(pair.Name, "warn", "could not save that this server does not allow resuming uploads: "+err.Error())
		}
	}}
}

func (r *run) uploadsResume() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.opts.noUploadResume
}

// stopUploadResume switches the run, and the saved connection, to uploads
// that start from the beginning, after the server refused to reopen a partial.
func (r *run) stopUploadResume(reason string) {
	r.mu.Lock()
	first := !r.opts.noUploadResume
	r.opts.noUploadResume = true
	r.mu.Unlock()
	if !first {
		return
	}
	r.info("this SFTP server does not allow resuming uploads (%s); uploads to it start from the beginning. Reset this under Connections", reason)
	if r.opts.uploadResumeRefused != nil {
		r.opts.uploadResumeRefused()
	}
}

// abandon marks a partial that can no longer be used for deletion at the end of the run.
func (r *run) abandon(p string) {
	r.mu.Lock()
	r.abandoned = append(r.abandoned, p)
	r.mu.Unlock()
}

// deleteAbandoned removes unusable partials where the server allows it and
// reports a refusal once per run.
func (r *run) deleteAbandoned() {
	r.mu.Lock()
	files := r.abandoned
	r.abandoned = nil
	r.mu.Unlock()
	failed := 0
	var last error
	for _, p := range files {
		if err := r.c.Delete(r.ctx, p); err != nil {
			failed++
			last = err
		}
	}
	if failed > 0 {
		r.info("could not delete %d unusable temporary upload files on the server (%s); they are removed later if the server allows it", failed, sshfs.StatusText(last))
	}
}

// replaceRemote publishes tmp over an existing server file when the server
// refuses to rename onto it: it removes the old copy of this file first.
func (r *run) replaceRemote(tmp, final string, moveErr error) error {
	if err := r.c.Delete(r.ctx, final); err != nil {
		return fmt.Errorf("the server refused to replace %q (%s) and to remove the old copy (%s)", final, sshfs.StatusText(moveErr), sshfs.StatusText(err))
	}
	if err := r.c.MoveNew(r.ctx, tmp, final); err != nil {
		return fmt.Errorf("removed the old copy of %q, but the server refused to put the new one in place (%s); it uploads again on the next run", final, sshfs.StatusText(err))
	}
	return nil
}

// noteResumeProbe saves what Test connection found about resuming uploads on
// a saved connection to the same host and user, and describes it.
func (a *App) noteResumeProbe(id string, server config.SFTPServer, probe sshfs.ResumeProbe) (string, string) {
	var state, text string
	switch {
	case !probe.Checked:
		text = fmt.Sprintf("Upload resume: couldn't check it in %s (%s).", probe.Folder, probe.Reason)
	case probe.Allowed:
		state, text = "on", "Upload resume: On. The server lets an interrupted upload continue where it stopped."
	default:
		state, text = "off", fmt.Sprintf("Upload resume: Off. This server doesn't allow reopening files (%s), so an interrupted upload starts again from the beginning.", probe.Reason)
	}
	if probe.Leftover != "" {
		text += fmt.Sprintf(" The server would not delete the test file %s; remove it there if you can.", probe.Leftover)
	}
	if state == "" || id == NewConnectionID {
		return state, text
	}
	prior, err := connectionInput(a.cfg.Get(), config.ProtocolSFTP, id)
	if err != nil || prior.SFTP.Address != server.Address || prior.SFTP.Username != server.Username {
		return state, text
	}
	if err := a.setNoUploadResume(id, state == "off"); err != nil {
		text += " Could not save this setting: " + err.Error()
	}
	return state, text
}

// probeUploadResume checks once per connection and app run whether the
// server reopens partial files, so that no upload sends data into a partial
// the server will not let it continue.
func (a *App) probeUploadResume(c remote.Client, pair config.Pair, opts *runOptions) {
	prober, ok := c.(interface {
		ProbeUploadResumeIn(string) sshfs.ResumeProbe
	})
	if !ok || opts.noUploadResume || pair.Direction == config.DirDownload {
		return
	}
	a.mu.Lock()
	done := a.probed[pair.ConnectionID]
	if a.probed == nil {
		a.probed = map[string]bool{}
	}
	a.probed[pair.ConnectionID] = true
	a.mu.Unlock()
	if done {
		return
	}
	probe := prober.ProbeUploadResumeIn(pair.Remote)
	if !probe.Checked || probe.Allowed {
		return
	}
	opts.noUploadResume = true
	a.Log(pair.Name, "info", fmt.Sprintf("this SFTP server does not allow resuming uploads (%s); uploads to it start from the beginning. Reset this under Connections", probe.Reason))
	if opts.uploadResumeRefused != nil {
		opts.uploadResumeRefused()
	}
}

// warnDatesOnce shows a connection's date warning once per app run, not on
// every sync of every pair that uses it.
func (a *App) warnDatesOnce(c remote.Client, pair config.Pair) {
	dates, ok := c.(interface{ DateWarning() string })
	if !ok || pair.Direction == config.DirDownload {
		return
	}
	warning := dates.DateWarning()
	if warning == "" {
		return
	}
	a.mu.Lock()
	done := a.dated[pair.ConnectionID]
	if a.dated == nil {
		a.dated = map[string]bool{}
	}
	a.dated[pair.ConnectionID] = true
	a.mu.Unlock()
	if !done {
		a.Log(pair.Name, "warn", warning)
	}
}
