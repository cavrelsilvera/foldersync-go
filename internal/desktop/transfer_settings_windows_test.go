package desktop

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

func TestPairEditorSavesIndependentSFTPLimits(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	dir := t.TempDir()
	settings, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.Update(func(c *config.Config) error {
		c.SFTP.Address = "nas.example.test:22"
		c.Server.URL = "https://dav.example.test/"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	app, err := core.Open(dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	pair, err := app.SavePair(config.Pair{Name: "Archive", Local: t.TempDir(), Remote: "/archive",
		Transport: config.ProtocolSFTP, Direction: config.DirTwoWay, UploadFiles: 4})
	if err != nil {
		t.Fatal(err)
	}
	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	p := pairEditor{owner: d, original: pair}
	if err := p.create(); err != nil {
		t.Fatal(err)
	}
	defer p.dialog.Dispose()
	if p.uploadFiles.CurrentIndex() != 4 || p.downloadFiles.CurrentIndex() != 0 {
		t.Fatal("the saved upload limit and the Automatic download default were not loaded")
	}
	if !p.uploadFiles.Enabled() || !p.downloadFiles.Enabled() {
		t.Fatal("both limits should be available for two-way SFTP")
	}
	p.selectProtocol(config.ProtocolWebDAV)
	if p.uploadFiles.Enabled() || p.downloadFiles.Enabled() || !strings.Contains(p.transferHint.Text(), "WebDAV") {
		t.Fatal("WebDAV should explain why both transfer limits are disabled")
	}
	p.selectProtocol(config.ProtocolSFTP)
	p.direction.SetCurrentIndex(0)
	if !p.uploadFiles.Enabled() || p.downloadFiles.Enabled() || !strings.Contains(p.transferHint.Text(), "Upload only") {
		t.Fatal("upload-only SFTP should explain why the download limit is disabled")
	}
	p.direction.SetCurrentIndex(2)
	p.downloadFiles.SetCurrentIndex(12)
	p.dialog.Starting().Attach(p.prepareSave)
	p.dialog.FormBase.Run()
	got := app.Config().Pairs[0]
	if got.UploadLimit() != 4 || got.DownloadLimit() != 12 {
		t.Fatalf("saved upload/download limits are %d/%d", got.UploadLimit(), got.DownloadLimit())
	}
}
