package config

import (
	"encoding/json"
	"strings"
	"testing"
)

// The JSON shape other ports read: protocol "network", folder in network.path.
func TestNetworkConnectionJSON(t *testing.T) {
	in := Connection{ID: "c1", Name: "NAS", Protocol: ProtocolNetwork, Network: NetworkFolder{Path: `\\nas\share\backup`}}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"c1","name":"NAS","protocol":"network","network":{"path":"\\\\nas\\share\\backup"}}`
	if string(b) != want {
		t.Fatalf("json = %s\nwant   %s", b, want)
	}
	var out Connection
	if err := json.Unmarshal(b, &out); err != nil || out != in {
		t.Fatalf("round trip = %+v, %v", out, err)
	}
	other, _ := json.Marshal(Connection{ID: "c2", Protocol: ProtocolSFTP, SFTP: SFTPServer{Address: "h:22"}})
	if strings.Contains(string(other), "network") {
		t.Errorf("other connections carry a network field: %s", other)
	}
	if !KnownProtocol(ProtocolNetwork) {
		t.Error("network is not a known protocol")
	}
}
