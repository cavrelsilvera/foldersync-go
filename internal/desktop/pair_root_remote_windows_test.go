package desktop

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

// A new FTP with TLS pair with remote folder "/" saves; "/" is the server's
// top folder, not an empty field.
func TestPairEditorSavesRootRemoteOverFTPS(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	dir := t.TempDir()
	settings, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.Update(func(c *config.Config) error {
		c.Connections = append(c.Connections, config.Connection{ID: "ftps1", Name: "Airlocker", Protocol: config.ProtocolFTP,
			FTP: config.FTPServer{Address: "ftp.example.test:21", Username: "user"}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	app, err := core.Open(dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	p := pairEditor{owner: d}
	if err := p.create(); err != nil {
		t.Fatal(err)
	}
	defer p.dialog.Dispose()
	p.selectProtocol(config.ProtocolFTP)
	p.name.SetText("Airlocker out")
	p.local.SetText(t.TempDir())
	p.remote.SetText("/")
	p.prepareSave()
	if msg := p.message.Text(); strings.Contains(msg, "required") || strings.Contains(msg, "enter the") {
		t.Fatalf("saving remote / over FTP with TLS: %q", msg)
	}
	pairs := app.Config().Pairs
	if len(pairs) != 1 || pairs[0].Remote != "/" || pairs[0].Protocol() != config.ProtocolFTP {
		t.Fatalf("saved pairs = %+v, message %q", pairs, p.message.Text())
	}
}
