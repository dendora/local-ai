package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

//go:embed assets/local.gpu-wired-limit.plist patches/*.patch
var assets embed.FS

const (
	plistPath  = "/Library/LaunchDaemons/local.gpu-wired-limit.plist"
	patchName  = "patches/comfyui-gguf-qwen-image21.patch"
	patchMark  = "qwen_image21"
	ggufRepo   = "https://github.com/city96/ComfyUI-GGUF"
	comfyRepo  = "https://github.com/comfyanonymous/ComfyUI"
	opencodeIn = ".config/opencode/opencode.json"
)

// step is one setup action: done reports whether it can be skipped, do performs it.
// do may print a manual command instead (sudo steps).
type step struct {
	name string
	done func() bool
	do   func() error
	todo string // what dry-run says
}

func runSetup(reg *Registry, home string, args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	dry := fs.Bool("dry-run", false, "show what would be done, change nothing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	im := reg.Image["qwen-image"]
	node := filepath.Join(im.Home, "custom_nodes", "ComfyUI-GGUF")
	venvPy := filepath.Join(im.Home, ".venv", "bin", "python")
	cacheDir := filepath.Join(home, ".cache", "lai")
	ocPath := filepath.Join(home, opencodeIn)
	want, _ := assets.ReadFile("assets/local.gpu-wired-limit.plist")

	steps := []step{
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
		{"OpenCode entries", func() bool { added, _ := mergeOpencode(reg, ocPath, false); return len(added) == 0 },
			func() error {
				added, err := mergeOpencode(reg, ocPath, true)
				fmt.Println("     added:", strings.Join(added, ", "))
				return err
			}, "add missing local/* models to " + ocPath},
	}
	for _, s := range steps {
		switch {
		case s.done():
			fmt.Printf("ok    %s\n", s.name)
		case *dry:
			fmt.Printf("todo  %s: %s\n", s.name, s.todo)
		default:
			fmt.Printf("do    %s\n", s.name)
			if err := s.do(); err != nil {
				return fmt.Errorf("%s: %w", s.name, err)
			}
		}
	}
	for _, it := range reg.Items() {
		for _, lf := range it.Files {
			if !exists(lf.Path) {
				fmt.Printf("todo  model %s: lai pull %s\n", it.Key, it.Key)
				break
			}
		}
	}
	return nil
}

func have(bin string) bool { _, err := exec.LookPath(bin); return err == nil }

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func fileHas(path, s string) bool {
	b, err := os.ReadFile(path)
	return err == nil && strings.Contains(string(b), s)
}

func llamaHasLazyMode() bool {
	out, err := exec.Command("llama-server", "--help").CombinedOutput()
	return err == nil && strings.Contains(string(out), "--lazy-mode")
}

func sh(dir, name string, args ...string) error {
	c := exec.Command(name, args...)
	c.Dir, c.Stdout, c.Stderr = dir, os.Stdout, os.Stderr
	return c.Run()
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

// mergeOpencode adds the registry's chat models to provider.local.models in opencode.json,
// keeping everything already there. It writes only when write is true and something was added.
func mergeOpencode(reg *Registry, path string, write bool) ([]string, error) {
	cfg := map[string]any{"$schema": "https://opencode.ai/config.json"}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &cfg); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	provider := sub(cfg, "provider")
	local := sub(provider, "local")
	if _, ok := local["npm"]; !ok {
		local["npm"] = "@ai-sdk/openai-compatible"
		local["name"] = "Local (llama.cpp)"
		local["options"] = map[string]any{"baseURL": fmt.Sprintf("http://127.0.0.1:%d/v1", portChat)}
	}
	models := sub(local, "models")
	var added []string
	for _, k := range sortedKeys(reg.Chat) {
		c := reg.Chat[k]
		if _, ok := models[c.OpencodeID]; ok || c.OpencodeID == "" {
			continue
		}
		models[c.OpencodeID] = map[string]any{
			"name": c.Name + " (lai chat " + k + ")", "tool_call": true, "reasoning": true,
			"limit": map[string]any{"context": c.Ctx, "output": 8192},
		}
		added = append(added, c.OpencodeID)
	}
	if !write || len(added) == 0 {
		return added, nil
	}
	b, _ := json.MarshalIndent(cfg, "", "  ")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	return added, os.WriteFile(path, append(b, '\n'), 0o644)
}

// sub returns m[key] as a map, creating it when missing.
func sub(m map[string]any, key string) map[string]any {
	if s, ok := m[key].(map[string]any); ok {
		return s
	}
	s := map[string]any{}
	m[key] = s
	return s
}
