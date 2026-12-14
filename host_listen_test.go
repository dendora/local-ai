package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHostTomlListen(t *testing.T) {
	home := t.TempDir()
	os.MkdirAll(filepath.Dir(hostPath(home)), 0o755)
	os.WriteFile(hostPath(home), []byte("listen = \"tailscale\"\n"), 0o644)
	h, err := LoadHost(home)
	if err != nil || h.Listen != "tailscale" {
		t.Fatalf("%+v %v", h, err)
	}
	addr, err := listenAddr(h.Listen, func() (string, error) { return "100.64.0.7", nil })
	if err != nil || addr != "100.64.0.7:15240" {
		t.Errorf("%q %v", addr, err)
	}
}

func TestOwnServerURLFollowsListen(t *testing.T) {
	home := t.TempDir()
	tailnet := func() (string, error) { return "100.64.0.7", nil }
	if got := ownServerURL(home, tailnet); got != localURL {
		t.Errorf("no host.toml: %s", got)
	}
	os.MkdirAll(filepath.Dir(hostPath(home)), 0o755)
	for listen, want := range map[string]string{
		"tailscale":         "http://100.64.0.7:15240",
		"0.0.0.0:15240":     "http://127.0.0.1:15240",
		"192.168.1.20:9000": "http://192.168.1.20:9000",
	} {
		os.WriteFile(hostPath(home), []byte("listen = \""+listen+"\"\n"), 0o644)
		if got := ownServerURL(home, tailnet); got != want {
			t.Errorf("listen %s: %s, want %s", listen, got, want)
		}
	}
}
