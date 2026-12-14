package main

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
	serverFlag := fs.Bool("server", false, "set this machine up to run models: engines, ComfyUI on a Mac, models to pull (without it: client only, OpenCode)")
	autostartFlag := fs.Bool("autostart", false, "with --server: start lai server at boot/login (macOS LaunchAgent, Windows scheduled task, Linux systemd user unit)")
	listenFlag := fs.String("listen", "", "with --autostart: the server's --listen value (default: this machine only; on Windows tailscale when it is installed)")
	imageFlag := fs.Bool("image", false, "with --server: also set up ComfyUI for pictures on Windows/Linux (a Mac server gets it anyway)")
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
	if !*serverFlag && (*autostartFlag || *imageFlag || *listenFlag != "" || *engineFlag != "") {
		return fmt.Errorf("--autostart, --image, --listen and --engine set up a server: add --server")
	}
	var steps []step
	if *serverFlag {
		ps, err := platformSteps(reg, home, engine)
		if err != nil {
			return err
		}
		steps = ps
		if *imageFlag {
			is, err := imageSetupSteps(home)
			if err != nil {
				return err
			}
			steps = append(steps, is...)
		}
		// The profile keeps the machine's default engine; installing another one with --engine does not change it.
		steps = append(steps,
			step{"host profile (" + hostPath(home) + ")", func() bool { return exists(hostPath(home)) },
				func() error { return host.WriteIfMissing(home) },
				"write engine = " + host.Engine + ", gpu = " + host.GPU})
		if *autostartFlag {
			st, err := autostartStep(home, *listenFlag)
			if err != nil {
				return err
			}
			steps = append(steps, st)
		}
	}
	if oc, ok := opencodeStep(reg, home); ok {
		steps = append(steps, oc)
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
	if !*serverFlag {
		return nil
	}
	for _, k := range reg.todoModels(engine, host.GPU) {
		fmt.Printf("todo  model %s: lai pull %s (with the server running)\n", k, k)
	}
	return nil
}

// todoModels lists, in registry order, the models a server with this engine and GPU can run and has not downloaded.
func (reg *Registry) todoModels(engine, gpu string) []string {
	var out []string
	for _, k := range sortedKeys(reg.Chat) {
		if reg.isVariant(k) {
			continue
		}
		if run, err := reg.serverRun(k, engine, gpu); err == nil {
			if have, total := countFiles(run.files()); have < total {
				out = append(out, k)
			}
		}
	}
	for _, k := range sortedKeys(reg.Image) {
		if im := reg.Image[k]; im.imageRunnable(gpu) {
			var paths []string
			for _, f := range im.Files {
				paths = append(paths, im.filePath(f))
			}
			if have, total := countFiles(paths); have < total {
				out = append(out, k)
			}
		}
	}
	return out
}

// opencodeStep writes one OpenCode provider per host in hosts.toml; it applies where OpenCode is in use.
func opencodeStep(reg *Registry, home string) (step, bool) {
	ocPath := filepath.Join(home, opencodeIn)
	if !exists(filepath.Dir(ocPath)) && !have("opencode") {
		return step{}, false
	}
	set, err := LoadHosts(home)
	if err != nil {
		return step{name: "OpenCode entries", done: func() bool { return false }, do: func() error { return err }, todo: err.Error()}, true
	}
	var cache []ocHost
	hosts := func() []ocHost { // asked once, and only when the step is looked at
		if cache == nil {
			for _, r := range fetchAll(set.List) {
				cache = append(cache, ocHost{r.Host, r.Models, r.Err == nil})
			}
		}
		return cache
	}
	return step{"OpenCode entries", func() bool { added, _ := mergeOpencode(reg, ocPath, hosts(), false); return len(added) == 0 },
		func() error {
			added, err := mergeOpencode(reg, ocPath, hosts(), true)
			fmt.Println("     added:", strings.Join(added, ", "))
			for _, h := range hosts() {
				if !h.Online {
					fmt.Printf("     %s: offline, its models are not added (run lai setup again when it is up)\n", h.Name)
				}
			}
			return err
		}, "one provider per host in " + hostsPath(home) + ", with the models it can run, in " + ocPath}, true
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

// ocHost is a host as OpenCode setup sees it: its models when it answered.
type ocHost struct {
	HostEntry
	Models map[string]ModelInfo
	Online bool
}

// Providers lai wrote before hosts.toml (one for this Mac, one for "the PC") carry these names.
var oldProviderNames = map[string]string{"local": "Local (llama.cpp)", "pc": "PC (lai server)"}

const providerSuffix = " (lai server)"

// laiOwned: a provider lai wrote (its display name says so); its address follows hosts.toml.
func laiOwned(p map[string]any) bool {
	n, _ := p["name"].(string)
	return strings.HasSuffix(n, providerSuffix) || n == oldProviderNames["local"] || n == oldProviderNames["pc"]
}

// laiModelIDs are the OpenCode ids lai writes: every chat model's opencode_id (or its key).
func laiModelIDs(reg *Registry) map[string]bool {
	ids := map[string]bool{}
	for k, c := range reg.Chat {
		ids[k] = true
		if c.OpencodeID != "" {
			ids[c.OpencodeID] = true
		}
	}
	return ids
}

// hasUserModels: a model in the provider that lai did not write (an id that is not one of lai's).
func hasUserModels(reg *Registry, p map[string]any) bool {
	ids := laiModelIDs(reg)
	models, _ := p["models"].(map[string]any)
	for id := range models {
		if !ids[id] {
			return true
		}
	}
	return false
}

// mergeOpencode keeps everything in opencode.json and adds what is missing: one provider per host that answered,
// named after the host (baseURL = its address + /v1, options.timeout), with the chat models that host can run
// under their OpenCode ids (a model that has a picture reader on that host gets image input). A provider that
// exists keeps the user's changes; a lai-written one follows the host's address. The providers lai wrote before
// hosts.toml ("local", "pc") are removed once no host carries that name and they hold no models of the user's.
// It writes only when write is true and something changed.
func mergeOpencode(reg *Registry, path string, hosts []ocHost, write bool) ([]string, error) {
	cfg := map[string]any{"$schema": "https://opencode.ai/config.json"}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &cfg); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	var added []string
	provider := sub(cfg, "provider")
	anyOnline := false
	for _, h := range hosts {
		if !h.Online {
			continue
		}
		anyOnline = true
		p := sub(provider, h.Name)
		want := h.URL + "/v1"
		if _, ok := p["npm"]; !ok {
			p["npm"] = "@ai-sdk/openai-compatible"
			p["name"] = h.Name + providerSuffix
			added = append(added, "provider "+h.Name)
		}
		opts := sub(p, "options")
		if u, ok := opts["baseURL"].(string); !ok || u == "" || (u != want && laiOwned(p)) {
			opts["baseURL"] = want
			added = append(added, h.Name+" baseURL "+want)
		}
		if _, ok := opts["timeout"]; !ok {
			opts["timeout"] = openCodeTimeout
			added = append(added, h.Name+" timeout")
		}
		models := sub(p, "models")
		for _, k := range sortedKeys(reg.Chat) {
			mi, ok := h.Models[k]
			if !ok || mi.Kind != kindChat {
				continue
			}
			id := reg.Chat[k].OpencodeID
			if id == "" {
				id = k
			}
			t := reg.Chat[reg.variantKey(k, mi.Engine)] // the build that host runs: its name and context
			if _, ok := models[id]; !ok {
				models[id] = openCodeModel(t, k)
				added = append(added, h.Name+"/"+id)
			} else if m, ok := models[id].(map[string]any); ok {
				if n, _ := m["name"].(string); strings.Contains(n, "(lai chat ") { // the old, long name lai wrote
					m["name"] = openCodeModel(t, k)["name"]
					added = append(added, h.Name+"/"+id+" shorter name")
				}
			}
			if m, ok := models[id].(map[string]any); ok && mi.Vision && m["attachment"] == nil {
				m["attachment"] = true // OpenCode then offers image input for this model
				m["modalities"] = map[string]any{"input": []any{"text", "image"}, "output": []any{"text"}}
				added = append(added, h.Name+"/"+id+" images")
			}
		}
	}
	if anyOnline {
		for _, old := range []string{"local", "pc"} {
			named := false
			for _, h := range hosts {
				named = named || h.Name == old
			}
			p, ok := provider[old].(map[string]any)
			if ok && !named && p["name"] == oldProviderNames[old] && !hasUserModels(reg, p) {
				delete(provider, old)
				added = append(added, "removed provider "+old+" (replaced by one per host)")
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
		"name": key + " · " + c.Name, "tool_call": true, "reasoning": true, // the key first: OpenCode cuts long names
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
// for `lai server`, with --listen when given, and, for a tailnet listener, opens TCP 15240 to the tailnet only.
// exe is the full path of lai.exe.
func serverAdminCommand(user, exe, listen string) string {
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	arg := "server"
	if listen != "" {
		arg += " --listen " + listen
	}
	parts := []string{
		"$a = New-ScheduledTaskAction -Execute " + q(exe) + " -Argument " + q(arg),
		"$t = New-ScheduledTaskTrigger -AtStartup",
		"$p = New-ScheduledTaskPrincipal -UserId " + q(user) + " -LogonType S4U",
		"$s = New-ScheduledTaskSettingsSet -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1) -ExecutionTimeLimit (New-TimeSpan -Seconds 0) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries",
		"Register-ScheduledTask -TaskName 'lai server' -Action $a -Trigger $t -Principal $p -Settings $s -Force",
	}
	if listen == "tailscale" {
		parts = append(parts,
			"Remove-NetFirewallRule -DisplayName 'lai server' -ErrorAction SilentlyContinue",
			fmt.Sprintf("New-NetFirewallRule -DisplayName 'lai server' -Direction Inbound -Action Allow -Protocol TCP -LocalPort %d -RemoteAddress 100.64.0.0/10 -Profile Any", portChat))
	}
	return strings.Join(append(parts, "Start-ScheduledTask -TaskName 'lai server'"), "; ")
}

func serverArgs(listen string) []string {
	if listen == "" {
		return []string{"server"}
	}
	return []string{"server", "--listen", listen}
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

// launchAgentLabel names the macOS LaunchAgent `lai setup --server --autostart` writes.
const launchAgentLabel = "local.lai-server"

// launchAgentPlist is the LaunchAgent that runs `lai server` at login and keeps it running; output goes to logPath.
func launchAgentPlist(exe, listen, logPath string) string {
	var args strings.Builder
	for _, a := range append([]string{exe}, serverArgs(listen)...) {
		args.WriteString("<string>" + xmlEscape(a) + "</string>")
	}
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>` + launchAgentLabel + `</string>
  <key>ProgramArguments</key>
  <array>` + args.String() + `</array>
  <key>EnvironmentVariables</key><dict><key>LAI_SUPERVISED</key><string>1</string></dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>` + xmlEscape(logPath) + `</string>
  <key>StandardErrorPath</key><string>` + xmlEscape(logPath) + `</string>
</dict>
</plist>
`
}

// systemdUnit is the user unit that runs `lai server` and always restarts it (exit 75 is an update: LAI_SUPERVISED=1).
func systemdUnit(exe, listen string) string {
	quote := func(s string) string {
		if strings.ContainsAny(s, " \t\"'\\") {
			return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
		}
		return s
	}
	var parts []string
	for _, a := range append([]string{exe}, serverArgs(listen)...) {
		parts = append(parts, quote(a))
	}
	return "[Unit]\nDescription=lai server\n\n[Service]\nExecStart=" + strings.Join(parts, " ") + "\nEnvironment=LAI_SUPERVISED=1\nRestart=always\nRestartSec=10\n\n[Install]\nWantedBy=default.target\n"
}
