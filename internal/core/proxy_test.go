package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"foldersync/internal/config"
)

func TestProxySettingsKeepThePasswordOutOfConfig(t *testing.T) {
	app, err := Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	pass, proxyPass := "server-pass", "proxy-pass-123"
	in := ServerInput{ConnectionID: NewConnectionID, Name: "Office", URL: "https://nas.example.test:5006", Username: "user",
		Password: &pass, Proxy: config.ProxySettings{Mode: config.ProxyManual, Host: "http://proxy.example.test/", Port: 3128, Username: "me"}}
	if _, err := app.SaveWebDAV(in); err == nil || !strings.Contains(err.Error(), "proxy password") {
		t.Fatalf("saving a proxy user without its password must fail, got %v", err)
	}
	in.ProxyPassword = &proxyPass
	id, err := app.SaveWebDAV(in)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(app.Dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), proxyPass) || !strings.Contains(string(b), `"proxy.example.test"`) {
		t.Fatalf("config.json must hold the proxy host but not its password:\n%s", b)
	}
	view, err := app.WebDAVSettings(id)
	if err != nil || !view.HasProxyPass || view.Proxy.Port != 3128 || view.Proxy.Username != "me" {
		t.Fatalf("unexpected saved view %+v, err=%v", view, err)
	}
	profile, _ := findConnection(app.cfg.Get(), config.ProtocolWebDAV, id)
	proxy, err := webdavProxy(app.Dir, profile)
	if err != nil || proxy == nil || proxy.Pass != proxyPass || proxy.Host != "proxy.example.test" {
		t.Fatalf("the client would not use the saved proxy: %+v, err=%v", proxy, err)
	}
	moved := ServerInput{ConnectionID: id, URL: in.URL, Username: "user",
		Proxy: config.ProxySettings{Mode: config.ProxyManual, Host: "other-proxy.example.test", Port: 3128, Username: "me"}}
	if proxy, err := app.inputProxy(moved); err != nil || proxy.Pass != "" {
		t.Fatalf("the saved proxy password must not go to another proxy host: %+v, err=%v", proxy, err)
	}

	// Switching to the system proxy keeps the server password and drops the proxy password.
	in = ServerInput{ConnectionID: id, Name: "Office", URL: in.URL, Username: "user", Proxy: config.ProxySettings{Mode: config.ProxySystem}}
	if _, err := app.SaveWebDAV(in); err != nil {
		t.Fatal(err)
	}
	view, _ = app.WebDAVSettings(id)
	if view.HasProxyPass || view.Proxy != (config.ProxySettings{Mode: config.ProxySystem}) || !view.HasPassword {
		t.Fatalf("unexpected view after switching to the system proxy: %+v", view)
	}
	if files, _ := filepath.Glob(filepath.Join(app.Dir, "connection-*.bin")); len(files) != 1 {
		t.Fatalf("expected only the server password file to remain, found %d secret files", len(files))
	}
}

func TestCleanProxyRejectsBadInput(t *testing.T) {
	for _, in := range []config.ProxySettings{
		{Mode: "pac"},
		{Mode: config.ProxyManual, Port: 8080},
		{Mode: config.ProxyManual, Host: "proxy:8080", Port: 8080},
		{Mode: config.ProxyManual, Host: "https://proxy", Port: 8080},
		{Mode: config.ProxyManual, Host: "proxy", Port: 70000},
	} {
		if _, err := cleanProxy(in); err == nil {
			t.Errorf("cleanProxy(%+v) accepted bad input", in)
		}
	}
	if s, err := cleanProxy(config.ProxySettings{Mode: config.ProxySystem, Host: "ignored", Port: 1}); err != nil || s != (config.ProxySettings{Mode: config.ProxySystem}) {
		t.Errorf("the system proxy keeps no manual fields: %+v, %v", s, err)
	}
}
