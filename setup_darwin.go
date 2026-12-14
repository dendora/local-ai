//go:build darwin

package main

import (
	"bytes"
	"embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

//go:embed assets/local.gpu-wired-limit.plist patches/*.patch
var assets embed.FS

const (
	plistPath = "/Library/LaunchDaemons/local.gpu-wired-limit.plist"
	patchName = "patches/comfyui-gguf-qwen-image21.patch"
	patchMark = "qwen_image21"
	ggufRepo  = "https://github.com/city96/ComfyUI-GGUF"
	comfyRepo = "https://github.com/comfyanonymous/ComfyUI"
)

// platformSteps are the Mac steps: llama.cpp, ComfyUI, the GPU wired limit.
func platformSteps(reg *Registry, home, engine string) ([]step, error) {
	if engine != "llamacpp" {
		return nil, fmt.Errorf("no installer for engine %q on the Mac yet (only llamacpp)", engine)
	}
	im := reg.Image["qwen-image"]
	node := filepath.Join(im.Home, "custom_nodes", "ComfyUI-GGUF")
	venvPy := filepath.Join(im.Home, ".venv", "bin", "python")
	cacheDir := filepath.Join(home, ".cache", "lai")
	want, _ := assets.ReadFile("assets/local.gpu-wired-limit.plist")
	return []step{
		{"llama.cpp (brew)", func() bool { return have("llama-server") },
			func() error { return sh("", "brew", "install", "llama.cpp") }, "brew install llama.cpp"},
		{"llama.cpp supports --lazy-mode", llamaHasLazyMode,
			func() error { return fmt.Errorf("llama.cpp is too old for Qwen4: run brew upgrade llama.cpp") }, "brew upgrade llama.cpp"},
		{"ComfyUI clone", func() bool { return exists(filepath.Join(im.Home, "main.py")) },
			func() error { return sh("", "git", "clone", comfyRepo, im.Home) }, "git clone " + comfyRepo + " " + im.Home},
		{"ComfyUI venv + requirements", func() bool { return exists(venvPy) },
			func() error {
				if err := sh(im.Home, "uv", "venv", ".venv"); err != nil {
					return err
				}
				return sh(im.Home, "uv", "pip", "install", "--python", venvPy, "-r", "requirements.txt")
			}, "uv venv .venv && uv pip install -r requirements.txt (in " + im.Home + ")"},
		{"ComfyUI-GGUF node", func() bool { return exists(node) },
			func() error {
				if err := sh("", "git", "clone", ggufRepo, node); err != nil {
					return err
				}
				return sh(im.Home, "uv", "pip", "install", "--python", venvPy, "-r", filepath.Join(node, "requirements.txt"))
			}, "git clone " + ggufRepo + " " + node},
		{"ComfyUI-GGUF patch (qwen_image21)", func() bool { return fileHas(filepath.Join(node, "loader.py"), patchMark) },
			func() error { return applyPatch(node, cacheDir) }, "git apply " + patchName + " in " + node},
		{"GPU wired limit LaunchDaemon", func() bool { b, err := os.ReadFile(plistPath); return err == nil && bytes.Equal(b, want) },
			func() error { return printPlistCommand(cacheDir, want) }, "write plist to " + cacheDir + ", print the sudo command"},
	}, nil
}

// imageSetupSteps: a Mac's ComfyUI is part of the plain setup steps above.
func imageSetupSteps(home string) ([]step, error) {
	return nil, fmt.Errorf("--image is for Windows and Linux servers: a Mac gets ComfyUI from lai setup itself")
}

// autostartStep writes the LaunchAgent that starts lai server at login (user level, no sudo) and loads it.
func autostartStep(home, listen string) (step, error) {
	exe, err := os.Executable()
	if err != nil {
		return step{}, err
	}
	plist := filepath.Join(home, "Library", "LaunchAgents", launchAgentLabel+".plist")
	want := launchAgentPlist(exe, listen, filepath.Join(home, ".cache", "lai", "server.log"))
	target := fmt.Sprintf("gui/%d", os.Getuid())
	return step{"lai server at login (LaunchAgent " + plist + ")",
		func() bool { b, err := os.ReadFile(plist); return err == nil && string(b) == want },
		func() error {
			if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Join(home, ".cache", "lai"), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(plist, []byte(want), 0o644); err != nil {
				return err
			}
			exec.Command("launchctl", "bootout", target+"/"+launchAgentLabel).Run() // a changed plist replaces the loaded one
			return sh("", "launchctl", "bootstrap", target, plist)
		}, "write " + plist + " and load it with launchctl (no sudo)"}, nil
}

func llamaHasLazyMode() bool {
	out, err := exec.Command("llama-server", "--help").CombinedOutput()
	return err == nil && strings.Contains(string(out), "--lazy-mode")
}

func applyPatch(node, cacheDir string) error {
	b, _ := assets.ReadFile(patchName)
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return err
	}
	p := filepath.Join(cacheDir, filepath.Base(patchName))
	if err := os.WriteFile(p, b, 0o644); err != nil {
		return err
	}
	return sh(node, "git", "apply", p)
}

func printPlistCommand(cacheDir string, plist []byte) error {
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return err
	}
	p := filepath.Join(cacheDir, "local.gpu-wired-limit.plist")
	if err := os.WriteFile(p, plist, 0o644); err != nil {
		return err
	}
	fmt.Printf("     needs root, run:\n     sudo sh -c 'install -m 644 -o root -g wheel %s %s && launchctl bootstrap system %s'\n", p, plistPath, plistPath)
	return nil
}
