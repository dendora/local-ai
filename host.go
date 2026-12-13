package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/BurntSushi/toml"
)

// Host is the machine profile, ~/.config/lai/host.toml.
type Host struct {
	Engine string `toml:"engine"` // default chat engine
	GPU    string `toml:"gpu"`    // "metal" or "cuda"
	// Server is the lai server this machine drives, "http://sdnspc:15240"; empty means everything is local.
	Server string `toml:"server"`
	// IdleMinutes is how long lai server keeps an unused model loaded.
	IdleMinutes int `toml:"idle_minutes"`
}

func hostPath(home string) string { return filepath.Join(home, ".config", "lai", "host.toml") }

// defaultHost is what an absent host.toml means: today's setup on the Mac, Strata on Windows.
func defaultHost() Host {
	if runtime.GOOS == "darwin" {
		return Host{Engine: "llamacpp", GPU: "metal", IdleMinutes: 20}
	}
	return Host{Engine: "strata", GPU: "cuda", IdleMinutes: 20}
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
	if err := toml.Unmarshal(b, &h); err != nil {
		return h, fmt.Errorf("host.toml: %w", err)
	}
	if _, err := engineByName(h.Engine); err != nil {
		return h, fmt.Errorf("host.toml: %w", err)
	}
	if h.GPU != "metal" && h.GPU != "cuda" {
		return h, fmt.Errorf("host.toml: gpu %q must be metal or cuda", h.GPU)
	}
	if h.IdleMinutes < 1 {
		return h, fmt.Errorf("host.toml: idle_minutes must be at least 1")
	}
	h.Server = strings.TrimRight(h.Server, "/")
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
