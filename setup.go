package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const opencodeIn = ".config/opencode/opencode.json"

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
	engineFlag := fs.String("engine", "", "chat engine to install: "+engineList()+" (default: host.toml)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	host, err := LoadHost(home)
	if err != nil {
		return err
	}
	engine, err := chooseEngine(host, *engineFlag)
	if err != nil {
		return err
	}
	steps, err := platformSteps(reg, home, engine)
	if err != nil {
		return err
	}
	ocPath := filepath.Join(home, opencodeIn)
	// The profile keeps the machine's default engine; installing another one with --engine does not change it.
	steps = append(steps,
		step{"host profile (" + hostPath(home) + ")", func() bool { return exists(hostPath(home)) },
			func() error { return host.WriteIfMissing(home) },
			"write engine = " + host.Engine + ", gpu = " + host.GPU})
	if runtime.GOOS == "darwin" { // OpenCode runs on the Mac; the PC is reached through an SSH tunnel
		steps = append(steps, step{"OpenCode entries", func() bool { added, _ := mergeOpencode(reg, ocPath, false); return len(added) == 0 },
			func() error {
				added, err := mergeOpencode(reg, ocPath, true)
				fmt.Println("     added:", strings.Join(added, ", "))
				return err
			}, "add missing local/* models to " + ocPath})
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

func sh(dir, name string, args ...string) error {
	c := exec.Command(name, args...)
	c.Dir, c.Stdout, c.Stderr = dir, os.Stdout, os.Stderr
	return c.Run()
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
