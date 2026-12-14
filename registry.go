package main

import (
	_ "embed"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

//go:embed models.toml
var embeddedModels []byte

type File struct {
	URL    string `toml:"url"`
	SHA256 string `toml:"sha256"`
	Dest   string `toml:"dest"`
}

type Chat struct {
	Name       string `toml:"name"`
	Dir        string `toml:"dir"`
	Files      []File `toml:"files"`
	Ctx        int    `toml:"ctx"`
	Drafter    string `toml:"drafter"` // old entries: the llamacpp drafter (see Engines)
	OpencodeID string `toml:"opencode_id"`
	// PC names the key of this model's build on the PC ("uncensored-gsq"): on a lai server this name
	// (and its OpenCode id) runs that build. Empty: the same key runs there when it has PC engine settings.
	PC string `toml:"pc"`
	// PCOnly: llamacpp settings exist (for `lai load --engine llamacpp` on the PC) but the Mac does not run it.
	PCOnly bool `toml:"pc_only"`
	// Engines holds run settings per engine ([chat.X.engines.<engine>]). An entry without
	// any means llamacpp with the old top-level drafter, filled in by LoadRegistry.
	Engines map[string]EngineCfg `toml:"engines"`
}

// EngineCfg is what one engine needs to run a model beyond the files.
type EngineCfg struct {
	Args    []string `toml:"args"`    // extra engine arguments
	Drafter string   `toml:"drafter"` // key into [drafters], "" for none
	Family  string   `toml:"family"`  // strata
	Model   string   `toml:"model"`   // strata
	// Names are the file names Strata expects for the chat files, in order (it identifies a model
	// by name). lai hardlinks the files under these names in <dir>/.strata; empty: use the files as they are.
	Names []string `toml:"names"`
	// Vision turns on Strata's picture reader (on cards under 24 GB it runs on the CPU, no VRAM).
	Vision bool `toml:"vision"`
}

// Run is a chat model resolved for one engine.
type Run struct {
	Key        string
	Engine     string
	Chat       Chat
	Cfg        EngineCfg
	Drafter    Drafter
	HasDrafter bool
}

type Drafter struct {
	Dir  string   `toml:"dir"`
	File File     `toml:"file"`
	Args []string `toml:"args"`
}

type Image struct {
	Name string `toml:"name"`
	Home string `toml:"home"`
	// Models is a models directory for the PC's ComfyUI (files land in <models>/<dest>); Workflow names
	// the graph lai server builds ("klein", "zimage"). Both empty: the Mac's ComfyUI in Home.
	Models   string `toml:"models"`
	Workflow string `toml:"workflow"`
	Files    []File `toml:"files"`
	Defaults struct {
		W     int `toml:"w"`
		H     int `toml:"h"`
		Steps int `toml:"steps"`
	} `toml:"defaults"`
}

type Registry struct {
	Chat     map[string]Chat
	Drafters map[string]Drafter
	Image    map[string]Image
}

// Item is one pullable model with its files resolved to local paths.
type Item struct {
	Key, Name string
	Files     []LocalFile
}

type LocalFile struct {
	Path string
	File File
}

// LoadRegistry reads ~/.config/lai/models.toml if present, else the embedded one.
func LoadRegistry(home string) (*Registry, error) {
	data := embeddedModels
	if b, err := os.ReadFile(filepath.Join(home, ".config", "lai", "models.toml")); err == nil {
		data = b
	}
	var r Registry
	if err := toml.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("models.toml: %w", err)
	}
	if err := r.checkPinned(); err != nil {
		return nil, fmt.Errorf("models.toml: %w", err)
	}
	for k, c := range r.Chat {
		c.Dir = expand(c.Dir, home)
		if c.Engines == nil {
			c.Engines = map[string]EngineCfg{}
		}
		// The chat-level drafter is the Mac's llama.cpp setup: an entry that has one keeps llamacpp
		// even when it lists only other engines (cyber, uncensored add strata for the PC).
		if _, ok := c.Engines["llamacpp"]; !ok && (c.Drafter != "" || len(c.Engines) == 0) {
			c.Engines["llamacpp"] = EngineCfg{Drafter: c.Drafter}
		}
		for name, cfg := range c.Engines {
			if _, err := engineByName(name); err != nil {
				return nil, fmt.Errorf("models.toml: chat.%s: %w", k, err)
			}
			if name == "llamacpp" && cfg.Drafter == "" {
				cfg.Drafter = c.Drafter
				c.Engines[name] = cfg
			}
		}
		r.Chat[k] = c
	}
	for k, c := range r.Chat {
		if c.PC == "" {
			continue
		}
		if t, ok := r.Chat[c.PC]; !ok || c.PC == k || t.PC != "" {
			return nil, fmt.Errorf("models.toml: chat.%s: pc = %q must name another chat model without its own pc", k, c.PC)
		}
	}
	for k, d := range r.Drafters {
		d.Dir = expand(d.Dir, home)
		r.Drafters[k] = d
	}
	for k, i := range r.Image {
		i.Home = expand(i.Home, home)
		i.Models = expand(i.Models, home)
		r.Image[k] = i
	}
	return &r, nil
}

func expand(p, home string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[1:])
	}
	return p
}

// LocalName is dest if set, else the last part of the url.
func (f File) LocalName() string {
	if f.Dest != "" {
		return f.Dest
	}
	return path.Base(f.URL)
}

func (c Chat) paths() []string {
	var out []string
	for _, f := range c.Files {
		out = append(out, filepath.Join(c.Dir, f.LocalName()))
	}
	return out
}

// Run resolves a chat model for an engine.
func (r *Registry) Run(name, engine string) (Run, error) {
	c, ok := r.Chat[name]
	if !ok {
		return Run{}, fmt.Errorf("unknown chat model %q (%s)", name, strings.Join(sortedKeys(r.Chat), ", "))
	}
	cfg, ok := c.Engines[engine]
	if !ok {
		return Run{}, fmt.Errorf("chat model %q has no settings for engine %q (it has: %s)", name, engine, strings.Join(sortedKeys(c.Engines), ", "))
	}
	run := Run{Key: name, Engine: engine, Chat: c, Cfg: cfg}
	if cfg.Drafter != "" {
		d, ok := r.Drafters[cfg.Drafter]
		if !ok {
			return Run{}, fmt.Errorf("chat model %q: unknown drafter %q", name, cfg.Drafter)
		}
		run.Drafter, run.HasDrafter = d, true
	}
	return run, nil
}

// files lists every file this run needs on disk: model shards, then the drafter.
func (r Run) files() []string {
	out := r.Chat.paths()
	if r.HasDrafter {
		out = append(out, r.Drafter.path())
	}
	return out
}

// filePath is where a model file lives: <models>/<dest> for the PC's models, else <home>/models/<dest>.
func (im Image) filePath(f File) string {
	if im.Models != "" {
		return filepath.Join(im.Models, f.LocalName())
	}
	return filepath.Join(im.Home, "models", f.LocalName())
}

// serverImage reports whether lai server makes this model's pictures (the PC models), not the Mac's ComfyUI.
func (im Image) serverImage() bool { return im.Workflow != "" }

// defaultImageModel is what lai img asks a server for without --model.
const defaultImageModel = "klein"

// pcKey is the registry key a lai server runs for key (see Chat.PC).
func (r *Registry) pcKey(key string) string {
	if c, ok := r.Chat[key]; ok && c.PC != "" {
		return c.PC
	}
	return key
}

// pcTarget reports whether another model names key as its PC build (so key is not listed on its own).
func (r *Registry) pcTarget(key string) bool {
	for _, c := range r.Chat {
		if c.PC == key {
			return true
		}
	}
	return false
}

// runsOnMac: a llamacpp chat model, or a local (ComfyUI on the Mac) image model.
func (r *Registry) runsOnMac(key string) bool {
	if c, ok := r.Chat[key]; ok {
		_, ll := c.Engines["llamacpp"]
		return ll && !c.PCOnly
	}
	im, ok := r.Image[key]
	return ok && !im.serverImage()
}

// runsOnPC: a model with a PC build or non-llamacpp engine settings, or a picture model a server makes.
func (r *Registry) runsOnPC(key string) bool {
	if c, ok := r.Chat[key]; ok {
		return c.PC != "" || c.ownPC()
	}
	im, ok := r.Image[key]
	return ok && im.serverImage()
}

// ownPC: the model has settings for an engine a PC runs (anything but llamacpp), or is PC-only.
func (c Chat) ownPC() bool {
	if c.PCOnly {
		return true
	}
	for e := range c.Engines {
		if e != "llamacpp" {
			return true
		}
	}
	return false
}

// pcRun resolves a chat model for the engine a PC runs: the host's default when the model has settings
// for it, else its first non-llamacpp engine. The files it needs are Run.files (no drafter Strata does not use).
func (r *Registry) pcRun(key, hostEngine string) (Run, bool) {
	c, ok := r.Chat[key]
	if !ok {
		return Run{}, false
	}
	name := hostEngine
	if _, has := c.Engines[name]; !has {
		name = ""
		for _, e := range sortedKeys(c.Engines) {
			if e != "llamacpp" {
				name = e
				break
			}
		}
	}
	if name == "" {
		return Run{}, false
	}
	run, err := r.Run(key, name)
	return run, err == nil
}

func (d Drafter) path() string { return filepath.Join(d.Dir, d.File.LocalName()) }

// Items lists every model (chat first, then image), sorted by key within each kind.
func (r *Registry) Items() []Item {
	var items []Item
	for _, k := range sortedKeys(r.Chat) {
		c := r.Chat[k]
		it := Item{Key: k, Name: c.Name}
		for i, f := range c.Files {
			it.Files = append(it.Files, LocalFile{c.paths()[i], f})
		}
		seen := map[string]bool{}
		for _, e := range sortedKeys(c.Engines) {
			if d, ok := r.Drafters[c.Engines[e].Drafter]; ok && !seen[c.Engines[e].Drafter] {
				seen[c.Engines[e].Drafter] = true
				it.Files = append(it.Files, LocalFile{d.path(), d.File})
			}
		}
		items = append(items, it)
	}
	for _, k := range sortedKeys(r.Image) {
		im := r.Image[k]
		it := Item{Key: k, Name: im.Name}
		for _, f := range im.Files {
			it.Files = append(it.Files, LocalFile{im.filePath(f), f})
		}
		items = append(items, it)
	}
	return items
}

func (r *Registry) Item(key string) (Item, error) {
	var keys []string
	for _, it := range r.Items() {
		if it.Key == key {
			return it, nil
		}
		keys = append(keys, it.Key)
	}
	return Item{}, fmt.Errorf("unknown model %q (%s)", key, strings.Join(keys, ", "))
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

var hfResolve = regexp.MustCompile(`^https://huggingface\.co/[^/]+/[^/]+/resolve/([^/]+)/`)
var hfCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// checkPinned refuses Hugging Face URLs that follow a branch: a pinned commit cannot change under us.
func (r *Registry) checkPinned() error {
	var urls []string
	for _, c := range r.Chat {
		for _, f := range c.Files {
			urls = append(urls, f.URL)
		}
	}
	for _, im := range r.Image {
		for _, f := range im.Files {
			urls = append(urls, f.URL)
		}
	}
	for _, d := range r.Drafters {
		urls = append(urls, d.File.URL)
	}
	for _, u := range urls {
		if m := hfResolve.FindStringSubmatch(u); m != nil && !hfCommit.MatchString(m[1]) {
			return fmt.Errorf("%s follows %q: pin a commit (40 hex) instead", u, m[1])
		}
	}
	return nil
}
