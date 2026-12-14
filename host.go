package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/BurntSushi/toml"
)

// Host is this machine's server profile, ~/.config/lai/host.toml (read by `lai server` and `lai setup`).
// The hosts a client talks to are in hosts.toml (hosts.go).
type Host struct {
	Engine string `toml:"engine"` // default chat engine
	GPU    string `toml:"gpu"`    // "metal", "cuda" or "cpu"
	// IdleMinutes is how long lai server keeps an unused model loaded.
	IdleMinutes int `toml:"idle_minutes"`
	// Listen is lai server's address when --listen is not given (same values as --listen).
	Listen string `toml:"listen"`
}

func hostPath(home string) string { return filepath.Join(home, ".config", "lai", "host.toml") }

// defaultHost is what an absent host.toml means, from the OS and the GPU found: llama.cpp with Metal on a Mac,
// Strata on Windows, llama.cpp on Linux (CUDA when nvidia-smi is there).
func defaultHost() Host {
	switch runtime.GOOS {
	case "darwin":
		return Host{Engine: "llamacpp", GPU: "metal", IdleMinutes: 20}
	case "windows":
		return Host{Engine: "strata", GPU: "cuda", IdleMinutes: 20}
	}
	gpu := "cpu"
	if have("nvidia-smi") {
		gpu = "cuda"
	}
	return Host{Engine: "llamacpp", GPU: gpu, IdleMinutes: 20}
}

// LoadHost reads host.toml; missing keys (or file) take the defaults.
func LoadHost(home string) (Host, error) {
	h := defaultHost()
	b, err := os.ReadFile(hostPath(home))
	if os.IsNotExist(err) {
		return h, nil
	}
	if err != nil {
		return h, err
	}
	meta, err := toml.Decode(string(b), &h)
	if err != nil {
		return h, fmt.Errorf("host.toml: %w", err)
	}
	if meta.IsDefined("server") {
		return h, fmt.Errorf("host.toml: server moved to %s: lai host add <name> <url>", hostsPath(home))
	}
	if _, err := engineByName(h.Engine); err != nil {
		return h, fmt.Errorf("host.toml: %w", err)
	}
	if h.GPU != "metal" && h.GPU != "cuda" && h.GPU != "cpu" {
		return h, fmt.Errorf("host.toml: gpu %q must be metal, cuda or cpu", h.GPU)
	}
	if h.IdleMinutes < 1 {
		return h, fmt.Errorf("host.toml: idle_minutes must be at least 1")
	}
	return h, nil
}

// WriteIfMissing saves the profile once; an existing file is the user's and stays.
func (h Host) WriteIfMissing(home string) error {
	p := hostPath(home)
	if _, err := os.Stat(p); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(fmt.Sprintf("engine = %q\ngpu = %q\n", h.Engine, h.GPU)), 0o644)
}

// chooseEngine: the --engine flag wins over the host default.
func chooseEngine(h Host, flagValue string) (string, error) {
	if flagValue == "" {
		return h.Engine, nil
	}
	if _, err := engineByName(flagValue); err != nil {
		return "", err
	}
	return flagValue, nil
}
