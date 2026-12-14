package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// Opts are the per-start settings that are not part of the registry.
type Opts struct {
	Ctx, Port int
	Extra     []string // after "--", appended last
	GPU       string   // host profile: "metal" or "cuda"
}

// Engine runs a chat model and serves the OpenAI API on 127.0.0.1:Port.
type Engine interface {
	Name() string
	Available() error                       // binary found
	Args(r Run, o Opts) []string            // the argv after the binary
	Start(r Run, o Opts) (*exec.Cmd, error) // unstarted command, ready for runForeground
	Stop() error                            // engines that outlive their process; others stop by port owner
}

var engineNames = []string{"llamacpp", "strata", "betelgeuse"}

func engineByName(name string) (Engine, error) {
	switch name {
	case "llamacpp":
		return llamacpp{}, nil
	case "strata":
		return strata{}, nil
	case "betelgeuse":
		return betelgeuse{}, nil
	}
	return nil, fmt.Errorf("unknown engine %q (%s)", name, strings.Join(engineNames, ", "))
}

// engineRoot is where lai setup installs engines without admin rights.
func engineRoot(home string) string {
	if d := os.Getenv("LOCALAPPDATA"); d != "" && runtime.GOOS == "windows" {
		return filepath.Join(d, "lai", "engines")
	}
	return filepath.Join(home, ".local", "share", "lai", "engines")
}

// findBin looks on PATH, then in lai's engine directory.
func findBin(exe, dir string) (string, error) {
	if p, err := exec.LookPath(exe); err == nil {
		return p, nil
	}
	home, _ := os.UserHomeDir()
	root := filepath.Join(engineRoot(home), dir)
	want := exe
	if runtime.GOOS == "windows" {
		want += ".exe"
	}
	var found string
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.EqualFold(d.Name(), want) && found == "" {
			found = p
		}
		return nil
	})
	if found == "" {
		return "", fmt.Errorf("%s not found: run lai setup", exe)
	}
	return found, nil
}

func startWith(e Engine, bin string, r Run, o Opts, exe string) (*exec.Cmd, error) {
	cmd := exec.Command(bin, e.Args(r, o)...)
	if runtime.GOOS != "windows" { // Windows builds the command line from Args[0]: a bare name breaks .cmd launchers
		cmd.Args[0] = exe
	}
	cmd.Stdout, cmd.Stderr, cmd.Stdin = os.Stdout, os.Stderr, os.Stdin
	return cmd, nil
}

// drafterArgs is "-md <file> <drafter args>" or nothing.
func drafterArgs(r Run) []string {
	if !r.HasDrafter {
		return nil
	}
	return append([]string{"-md", r.Drafter.path()}, r.Drafter.Args...)
}

// llamaTail is the part shared by llama.cpp and Betelgeuse: context, template, Qwen sampling, address.
func llamaTail(o Opts) []string {
	args := []string{
		"-c", strconv.Itoa(o.Ctx), "--jinja",
		"--temp", "1.0", "--top-p", "0.95", "--top-k", "20", "--min-p", "0",
		"--host", "127.0.0.1", "--port", strconv.Itoa(o.Port),
	}
	return append(args, o.Extra...)
}

// --- llama.cpp

type llamacpp struct{}

func (llamacpp) Name() string { return "llamacpp" }
func (llamacpp) Available() error {
	_, err := findBin("llama-server", "llamacpp")
	return err
}

// Args are today's flags (measured on the M2/24 GB), plus the per-model engine args.
func (llamacpp) Args(r Run, o Opts) []string {
	args := []string{"-m", r.Chat.paths()[0]}
	if o.GPU == "metal" {
		args = append(args, "--load-mode", "mmap", "--lazy-mode", "on", "-ot", "per_layer_token_embd=CPU")
	}
	args = append(args, drafterArgs(r)...)
	args = append(args, r.Cfg.Args...)
	return append(args, llamaTail(o)...)
}
func (e llamacpp) Start(r Run, o Opts) (*exec.Cmd, error) {
	bin, err := findBin("llama-server", "llamacpp")
	if err != nil {
		return nil, err
	}
	return startWith(e, bin, r, o, "llama-server")
}
func (llamacpp) Stop() error { return nil }

// --- Betelgeuse (bel-server, llama.cpp-style arguments)

type betelgeuse struct{}

func (betelgeuse) Name() string { return "betelgeuse" }
func (betelgeuse) Available() error {
	_, err := findBin("bel-server", "betelgeuse")
	return err
}
func (betelgeuse) Args(r Run, o Opts) []string {
	args := []string{"-m", r.Chat.paths()[0]}
	args = append(args, drafterArgs(r)...)
	args = append(args, r.Cfg.Args...)
	return append(args, llamaTail(o)...)
}
func (e betelgeuse) Start(r Run, o Opts) (*exec.Cmd, error) {
	bin, err := findBin("bel-server", "betelgeuse")
	if err != nil {
		return nil, err
	}
	return startWith(e, bin, r, o, "bel-server")
}
func (betelgeuse) Stop() error { return nil }

// --- Strata (its launcher starts the server and returns; stop is a launcher command)

type strata struct{}

func (strata) Name() string { return "strata" }

// strataBin is strata on PATH, else the per-user install on Windows.
func strataBin() (string, error) {
	if p, err := exec.LookPath("strata"); err == nil {
		return p, nil
	}
	if d := os.Getenv("LOCALAPPDATA"); d != "" {
		p := filepath.Join(d, "Strata", "terminal", "current", "bin", "strata.cmd")
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("strata not found: run lai setup --engine strata")
}
func (strata) Available() error { _, err := strataBin(); return err }
func (strata) Args(r Run, o Opts) []string {
	return []string{
		"launch", "--model-path", strataModelPath(r),
		"--family", r.Cfg.Family, "--model", r.Cfg.Model,
		"--context", strconv.Itoa(o.Ctx), "--vision", onOff(r.Cfg.Vision), "--access", "local",
		"--port", strconv.Itoa(o.Port), "--yes", "--no-tui",
	}
}
func (e strata) Start(r Run, o Opts) (*exec.Cmd, error) {
	bin, err := strataBin()
	if err != nil {
		return nil, err
	}
	if err := linkStrataNames(r); err != nil {
		return nil, err
	}
	return startWith(e, bin, r, o, "strata")
}
func (strata) Stop() error {
	bin, err := strataBin()
	if err != nil {
		return err
	}
	cmd := exec.Command(bin, "launch", "--stop")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

// --- what lai started, for engines whose server is not our child (only Strata)

type chatState struct {
	Engine string `json:"engine"`
	Model  string `json:"model"`
}

func statePath(home string) string { return filepath.Join(home, ".cache", "lai", "chat.json") }

func writeState(home string, s chatState) error {
	if err := os.MkdirAll(filepath.Dir(statePath(home)), 0o755); err != nil {
		return err
	}
	b, _ := json.Marshal(s)
	return os.WriteFile(statePath(home), b, 0o644)
}

func readState(home string) (chatState, bool) {
	var s chatState
	b, err := os.ReadFile(statePath(home))
	if err != nil || json.Unmarshal(b, &s) != nil {
		return s, false
	}
	return s, true
}

func engineList() string { return strings.Join(engineNames, "|") }

// strataModelPath is the first chat file, under Strata's expected name when the registry gives one.
func strataModelPath(r Run) string {
	if len(r.Cfg.Names) == 0 {
		return r.Chat.paths()[0]
	}
	return filepath.Join(r.Chat.Dir, ".strata", r.Cfg.Names[0])
}

// linkStrataNames hardlinks the chat files under Strata's names (no extra disk space, no admin rights).
// A link that already points at the right file is kept; anything else under that name is replaced.
func linkStrataNames(r Run) error {
	if len(r.Cfg.Names) == 0 {
		return nil
	}
	src := r.Chat.paths()
	if len(r.Cfg.Names) != len(src) {
		return fmt.Errorf("%s: strata names (%d) do not match the files (%d)", r.Key, len(r.Cfg.Names), len(src))
	}
	dir := filepath.Join(r.Chat.Dir, ".strata")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for i, name := range r.Cfg.Names {
		dst := filepath.Join(dir, name)
		if a, err := os.Stat(src[i]); err != nil {
			return err
		} else if b, err := os.Stat(dst); err == nil && os.SameFile(a, b) {
			continue
		}
		os.Remove(dst)
		if err := os.Link(src[i], dst); err != nil {
			return fmt.Errorf("link %s for strata: %w", name, err)
		}
	}
	return nil
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}
