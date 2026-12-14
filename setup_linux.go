//go:build linux

package main

import (
	"fmt"
	"os"
	"path/filepath"
)

// platformSteps on Linux only report: lai cannot install an engine here yet (no tested installer), so the step
// says what is missing and where lai looks for it.
func platformSteps(reg *Registry, home, engine string) ([]step, error) {
	eng, err := engineByName(engine)
	if err != nil {
		return nil, err
	}
	where := map[string]string{
		"llamacpp":   "llama-server on PATH (a llama.cpp build for your GPU), or under " + filepath.Join(engineRoot(home), "llamacpp"),
		"strata":     "strata on PATH",
		"betelgeuse": "bel-server on PATH, or under " + filepath.Join(engineRoot(home), "betelgeuse"),
	}[engine]
	return []step{{"engine " + engine, func() bool { return eng.Available() == nil },
		func() error {
			return fmt.Errorf("lai cannot install %s on Linux yet: put %s, then run lai setup again", engine, where)
		},
		"install by hand: " + where}}, nil
}

// imageSetupSteps reports ComfyUI for pictures: on Linux it is installed by hand, lai finds it at the same place as on Windows.
func imageSetupSteps(home string) ([]step, error) {
	p := comfyPaths(home)
	return []step{{"ComfyUI (" + p.comfy + ")", func() bool { return exists(p.python) && exists(filepath.Join(p.comfy, "main.py")) && p.depsInstalled() },
		func() error {
			return fmt.Errorf("lai cannot install ComfyUI on Linux yet: create a Python venv at %s, clone ComfyUI into %s with the ComfyUI-GGUF node in custom_nodes, install torch and their requirements", p.venv, p.comfy)
		}, "install by hand: venv " + p.venv + ", ComfyUI in " + p.comfy}}, nil
}

// autostartStep writes the systemd user unit that starts lai server (user level, no sudo) and enables it.
func autostartStep(home, listen string) (step, error) {
	exe, err := os.Executable()
	if err != nil {
		return step{}, err
	}
	unit := filepath.Join(home, ".config", "systemd", "user", "lai-server.service")
	want := systemdUnit(exe, listen)
	return step{"lai server at login (systemd user unit " + unit + ")",
		func() bool { b, err := os.ReadFile(unit); return err == nil && string(b) == want },
		func() error {
			if err := os.MkdirAll(filepath.Dir(unit), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(unit, []byte(want), 0o644); err != nil {
				return err
			}
			if err := sh("", "systemctl", "--user", "daemon-reload"); err != nil {
				return err
			}
			if err := sh("", "systemctl", "--user", "enable", "--now", "lai-server.service"); err != nil {
				return err
			}
			fmt.Println("     to start it at boot without a login: loginctl enable-linger $USER")
			return nil
		}, "write " + unit + " and enable it with systemctl --user (no sudo)"}, nil
}
