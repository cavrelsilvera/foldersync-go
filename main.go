// FolderSync keeps local folders in sync with a WebDAV server over HTTPS.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/core"
	"foldersync/internal/dav"
	"foldersync/internal/platform"
	"foldersync/internal/secret"
)

const usage = `FolderSync ` + core.Version + `

Usage: foldersync [run|diag [URL]|version] [options]

  run               ` + runDescription + `
  diag [URL]        Test the NAS connection (uses the saved address by default)
  version           Show the version

Options (before URL for diag):
  --data-dir DIR    Folder for settings and sync state
  --no-tray         Linux only: use the terminal to stop FolderSync
` + signInHelp

func defaultDir() string {
	d, err := os.UserConfigDir()
	if err != nil {
		d = "."
	}
	return filepath.Join(d, "FolderSync")
}

type runOptions struct {
	noTray, startInTray bool
}

func run(dir string, options runOptions) error {
	app, err := core.Open(dir, 500*time.Millisecond)
	if errors.Is(err, core.ErrBusy) {
		if options.startInTray || showRunning(dir) {
			return nil
		}
		return errors.New(alreadyRunning)
	}
	if err != nil {
		return err
	}
	defer app.Close()
	return runInterface(app, options)
}

func main() {
	cmd, args := "run", os.Args[1:]
	if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		cmd, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	dataDir := fs.String("data-dir", defaultDir(), "")
	var options runOptions
	fs.BoolVar(&options.noTray, "no-tray", false, "")
	if runtime.GOOS == "windows" {
		fs.BoolVar(&options.startInTray, "start-in-tray", false, "")
	}
	fs.Usage = func() {}
	if err := fs.Parse(args); err != nil {
		platform.Console(true)
		fmt.Print(usage)
		platform.Pause()
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		os.Exit(2)
	}
	dir, err := filepath.Abs(*dataDir)
	if err != nil {
		fail(err)
	}
	switch {
	case cmd == "run" && fs.NArg() == 0:
		if err := run(dir, options); err != nil {
			platform.Alert("FolderSync: " + err.Error())
			fail(err)
		}
	case cmd == "diag" && fs.NArg() <= 1:
		platform.Console(true)
		diag(dir, fs.Arg(0))
		platform.Pause()
	case cmd == "version" && fs.NArg() == 0:
		platform.Console(true)
		fmt.Println(core.Version)
		platform.Pause()
	default:
		platform.Console(true)
		fmt.Print(usage)
		platform.Pause()
		os.Exit(2)
	}
}

func fail(err error) {
	platform.Console(true)
	fmt.Fprintln(os.Stderr, "FolderSync:", err)
	platform.Pause()
	os.Exit(1)
}

// diag prints the staged connection test, for cases where the page is not enough.
func diag(dir, rawURL string) {
	cfgFile, err := config.Open(dir)
	if err != nil {
		fmt.Println("Error:", err)
		os.Exit(1)
	}
	srv := cfgFile.Get().Server
	pass, _ := secret.Load(dir)
	o := dav.TLSOptions{Pin: srv.PinnedSHA256, AllowExpired: srv.AllowExpired}
	if rawURL != "" && rawURL != srv.URL {
		srv.URL, srv.Username, pass, o = rawURL, "", "", dav.TLSOptions{}
	}
	if srv.URL == "" {
		fmt.Println("No NAS address is saved. Usage: foldersync diag https://nas.example.com:5006")
		os.Exit(2)
	}
	exe, _ := os.Executable()
	fmt.Printf("FolderSync %s connection test\nProgram: %s\nAddress: %s\n\n", core.Version, exe, srv.URL)
	if o.Proxy, err = core.WebDAVProxy(dir, cfgFile.Get()); err != nil {
		fmt.Println("Error: cannot read the saved proxy password:", err)
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	d := dav.Diagnose(ctx, srv.URL, srv.Username, pass, o)
	for _, st := range d.Steps {
		mark := "OK  "
		if !st.OK {
			mark = "FAIL"
		}
		fmt.Printf("[%s] %-15s %s\n", mark, st.Name, st.Detail)
	}
	if c := d.Cert; c != nil {
		fmt.Printf("\nCertificate\n  Issued to:   %s\n  Issued by:   %s\n  Host names:  %s\n  Valid from:  %s\n  Valid until: %s\n  SHA-256:     %s\n",
			c.Subject, c.Issuer, strings.Join(c.Names, ", "), c.NotBefore.Local().Format(core.DateClockLayout), c.NotAfter.Local().Format(core.DateClockLayout), c.Fingerprint)
		for i, x := range c.Chain {
			state := ""
			if x.Expired {
				state = "  EXPIRED"
			} else if x.NotYet {
				state = "  NOT VALID YET"
			}
			fmt.Printf("  Chain %d:     %s: %s, valid %s to %s%s\n", i+1, x.Role, x.Subject,
				x.NotBefore.Local().Format("2 Jan 2006"), x.NotAfter.Local().Format("2 Jan 2006"), state)
		}
		for _, p := range c.Problems {
			fmt.Println("  Problem:     " + p.Text)
		}
		if rec := cfgFile.Get().Server.Pinned; rec != nil && o.Pin != "" {
			fmt.Printf("  Approved:    %s, valid until %s, approved on %s, SHA-256 %s\n", rec.Subject,
				rec.NotAfter.Local().Format("2 Jan 2006"), rec.ApprovedAt.Local().Format("2 Jan 2006"), o.Pin)
		}
	}
	if d.OK {
		fmt.Println("\nResult: the connection works.")
		return
	}
	fmt.Println("\nResult: failed.")
	os.Exit(1)
}
