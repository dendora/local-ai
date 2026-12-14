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
