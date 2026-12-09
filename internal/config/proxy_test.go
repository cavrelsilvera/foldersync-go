package config

import (
	"encoding/json"
	"testing"
)

func TestServerJSONWithoutProxyIsUnchanged(t *testing.T) {
	old := `{"url":"https://nas.example.com:5006","username":"user","pinnedSha256":"","allowExpired":false}`
	var s Server
	if err := json.Unmarshal([]byte(old), &s); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != old {
		t.Fatalf("a server without a proxy changed its JSON:\n got %s\nwant %s", b, old)
	}

	s.Proxy = ProxySettings{Mode: ProxyManual, Host: "proxy.example.com", Port: 8080, Username: "me"}
	if b, err = json.Marshal(s); err != nil {
		t.Fatal(err)
	}
	var back Server
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.Proxy != s.Proxy {
		t.Fatalf("proxy settings did not survive a round trip: %+v", back.Proxy)
	}
}
