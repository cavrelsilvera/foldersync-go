package desktop

import (
	"runtime"
	"testing"
	"time"

	"github.com/lxn/walk"
	"github.com/lxn/win"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

func TestConnectionFormLoadsAndSendsProxy(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	app, err := core.Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	password, proxyPassword := "test password", "proxy password"
	if err := app.SetServer(core.ServerInput{URL: "https://nas.example.test:5006", Username: "sync", Password: &password,
		Proxy:         config.ProxySettings{Mode: config.ProxyManual, Host: "proxy.example.test", Port: 3128, Username: "me"},
		ProxyPassword: &proxyPassword}); err != nil {
		t.Fatal(err)
	}
	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	p := d.connection
	if p.proxyMode.CurrentIndex() != 2 || !ownVisible(p.proxyManual) || p.proxyHost.Text() != "proxy.example.test" ||
		p.proxyPort.Text() != "3128" || p.proxyPass.Text() != "" {
		t.Fatalf("the form did not load the saved manual proxy: %d %v %q %q", p.proxyMode.CurrentIndex(), ownVisible(p.proxyManual), p.proxyHost.Text(), p.proxyPort.Text())
	}
	in, err := p.input()
	if err != nil || in.Proxy.Port != 3128 || in.Proxy.Username != "me" || in.ProxyPassword != nil {
		t.Fatalf("unexpected form input %+v, err=%v", in, err)
	}
	p.proxyMode.SetCurrentIndex(1)
	if ownVisible(p.proxyManual) {
		t.Fatal("manual proxy fields stay visible for the Windows system proxy")
	}
	if in, err = p.input(); err != nil || in.Proxy != (config.ProxySettings{Mode: config.ProxySystem}) {
		t.Fatalf("unexpected system proxy input %+v, err=%v", in.Proxy, err)
	}
}

// ownVisible ignores the hidden test window that holds the widget.
func ownVisible(w walk.Widget) bool {
	return win.GetWindowLong(w.Handle(), win.GWL_STYLE)&win.WS_VISIBLE != 0
}
