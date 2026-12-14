package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/user"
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
	serverFlag := fs.Bool("server", false, "Windows: print the admin command that starts lai server at boot")
	imageFlag := fs.Bool("image", false, "Windows: also install ComfyUI for lai server's pictures (uv, Python, torch; several GB)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *serverFlag {
		return printServerSetup()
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
	if *imageFlag {
		if runtime.GOOS != "windows" {
			return fmt.Errorf("--image is for the Windows PC (the Mac's ComfyUI is set up by lai setup)")
		}
		steps = append(steps, imageSteps(home)...)
	}
	ocPath := filepath.Join(home, opencodeIn)
	// The profile keeps the machine's default engine; installing another one with --engine does not change it.
	steps = append(steps,
		step{"host profile (" + hostPath(home) + ")", func() bool { return exists(hostPath(home)) },
			func() error { return host.WriteIfMissing(home) },
			"write engine = " + host.Engine + ", gpu = " + host.GPU})
	if runtime.GOOS == "darwin" { // OpenCode runs on the Mac; the PC is reached through an SSH tunnel
		steps = append(steps, step{"OpenCode entries", func() bool { added, _ := mergeOpencode(reg, ocPath, host.Server, false); return len(added) == 0 },
			func() error {
				added, err := mergeOpencode(reg, ocPath, host.Server, true)
				fmt.Println("     added:", strings.Join(added, ", "))
				return err
			}, "point local at :15240, add pc when host.toml has a server, add missing models in " + ocPath})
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
		if im, ok := reg.Image[it.Key]; ok && im.serverImage() && runtime.GOOS == "darwin" {
			continue // the PC's picture models are not the Mac's to pull
		}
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

// openCodeTimeout lets a first request survive a model auto-load on the server (ms).
const openCodeTimeout = 600000

// mergeOpencode keeps everything in opencode.json and adds what is missing: the local provider on
// 127.0.0.1:15240 (the old :8080 address is moved, other addresses stay), the registry's models with an
// OpenCode id, and, when server is set, a pc provider with the models that run on the PC
// (engine settings besides llamacpp, or a pc build: uncensored is pc/qwen4-uncensored; an existing
// pc/qwen4-uncensored-gsq entry stays). Both get options.timeout. It writes only when write is true and something changed.
func mergeOpencode(reg *Registry, path, server string, write bool) ([]string, error) {
	cfg := map[string]any{"$schema": "https://opencode.ai/config.json"}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &cfg); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	var added []string
	provider := sub(cfg, "provider")
	local := sub(provider, "local")
	localURL := fmt.Sprintf("http://127.0.0.1:%d/v1", portChat)
	if _, ok := local["npm"]; !ok {
		local["npm"] = "@ai-sdk/openai-compatible"
		local["name"] = "Local (llama.cpp)"
		added = append(added, "provider local")
	}
	opts := sub(local, "options")
	if u, ok := opts["baseURL"].(string); !ok || u == "" || u == "http://127.0.0.1:8080/v1" {
		if u != localURL {
			opts["baseURL"] = localURL
			added = append(added, "local baseURL "+localURL)
		}
	}
	if _, ok := opts["timeout"]; !ok {
		opts["timeout"] = openCodeTimeout
		added = append(added, "local timeout")
	}
	models := sub(local, "models")
	for _, k := range sortedKeys(reg.Chat) {
		c := reg.Chat[k]
		if _, ok := models[c.OpencodeID]; ok || c.OpencodeID == "" {
			continue
		}
		if !reg.runsOnMac(k) { // the Mac runs llama.cpp; a Strata-only model is the PC's
			continue
		}
		models[c.OpencodeID] = openCodeModel(c, k)
		added = append(added, c.OpencodeID)
	}
	if server != "" {
		pc := sub(provider, "pc")
		if _, ok := pc["npm"]; !ok {
			pc["npm"] = "@ai-sdk/openai-compatible"
			pc["name"] = "PC (lai server)"
			added = append(added, "provider pc")
		}
		popts := sub(pc, "options")
		if _, ok := popts["baseURL"]; !ok {
			popts["baseURL"] = server + "/v1"
			added = append(added, "pc baseURL "+server+"/v1")
		}
		if _, ok := popts["timeout"]; !ok {
			popts["timeout"] = openCodeTimeout
			added = append(added, "pc timeout")
		}
		pcModels := sub(pc, "models")
		for _, k := range sortedKeys(reg.Chat) {
			c := reg.Chat[k]
			if !reg.runsOnPC(k) || reg.pcTarget(k) { // a PC build named by another model is listed under that name
				continue
			}
			id := c.OpencodeID
			if id == "" {
				id = k
			}
			t := reg.Chat[reg.pcKey(k)] // the build the PC runs: its name, context and picture reader
			if _, ok := pcModels[id]; !ok {
				pcModels[id] = openCodeModel(t, k)
				added = append(added, "pc/"+id)
			}
			if m, ok := pcModels[id].(map[string]any); ok && t.Engines["strata"].Vision && m["attachment"] == nil {
				m["attachment"] = true // OpenCode then offers image input for this model
				m["modalities"] = map[string]any{"input": []any{"text", "image"}, "output": []any{"text"}}
				added = append(added, "pc/"+id+" images")
			}
		}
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

func openCodeModel(c Chat, key string) map[string]any {
	return map[string]any{
		"name": c.Name + " (lai chat " + key + ")", "tool_call": true, "reasoning": true,
		"limit": map[string]any{"context": c.Ctx, "output": 8192},
	}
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

// serverAdminCommand is the one PowerShell line (run as administrator, once) that registers the boot task
// for `lai server` and opens TCP 15240 to the tailnet only. exe is the full path of lai.exe.
func serverAdminCommand(user, exe string) string {
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	return strings.Join([]string{
		"$a = New-ScheduledTaskAction -Execute " + q(exe) + " -Argument 'server'",
		"$t = New-ScheduledTaskTrigger -AtStartup",
		"$p = New-ScheduledTaskPrincipal -UserId " + q(user) + " -LogonType S4U",
		"$s = New-ScheduledTaskSettingsSet -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1) -ExecutionTimeLimit (New-TimeSpan -Seconds 0) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries",
		"Register-ScheduledTask -TaskName 'lai server' -Action $a -Trigger $t -Principal $p -Settings $s -Force",
		"Remove-NetFirewallRule -DisplayName 'lai server' -ErrorAction SilentlyContinue",
		fmt.Sprintf("New-NetFirewallRule -DisplayName 'lai server' -Direction Inbound -Action Allow -Protocol TCP -LocalPort %d -RemoteAddress 100.64.0.0/10 -Profile Any", portChat),
		"Start-ScheduledTask -TaskName 'lai server'",
	}, "; ")
}

// printServerSetup prints the admin command; lai itself never elevates.
func printServerSetup() error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("--server is for the Windows PC")
	}
	u, err := user.Current()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	fmt.Printf("needs admin once; paste this into an elevated PowerShell:\n\n%s\n", serverAdminCommand(u.Username, exe))
	return nil
}
