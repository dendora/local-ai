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
	// Variants names, per engine, the key of the build a server with that engine runs for this model
	// (variants = { strata = "uncensored-gsq" }): the name (and its OpenCode id) stays one, the files differ.
	Variants map[string]string `toml:"variants"`
	// NeedsGPU limits the model to servers with that GPU ("cuda"); empty runs everywhere its engine does.
	NeedsGPU string `toml:"needs_gpu"`
	// Older spellings, still read: pc = "key" is a variant for every engine but llamacpp, pc_only = true is needs_gpu = "cuda".
	PC     string `toml:"pc"`
	PCOnly bool   `toml:"pc_only"`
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
	// Models is a models directory for a CUDA server's ComfyUI (files land in <models>/<dest>); Home is a Mac
	// server's ComfyUI (files in <home>/models/<dest>). Workflow names the graph lai server builds
	// ("qwen-image", "klein", "zimage").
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
		// The chat-level drafter is the llama.cpp setup: an entry that has one keeps llamacpp
		// even when it lists only other engines (cyber, uncensored add strata).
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
		if c.PC != "" {
			if c.Variants == nil {
				c.Variants = map[string]string{}
			}
			for _, e := range engineNames {
				if _, ok := c.Variants[e]; !ok && e != "llamacpp" {
					c.Variants[e] = c.PC
				}
			}
		}
		if c.PCOnly && c.NeedsGPU == "" {
			c.NeedsGPU = "cuda"
		}
		r.Chat[k] = c
	}
	for k, c := range r.Chat {
		for e, v := range c.Variants {
			if _, err := engineByName(e); err != nil {
				return nil, fmt.Errorf("models.toml: chat.%s: variants: %w", k, err)
			}
			if t, ok := r.Chat[v]; !ok || v == k || len(t.Variants) > 0 {
				return nil, fmt.Errorf("models.toml: chat.%s: variants.%s = %q must name another chat model without variants of its own", k, e, v)
			}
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

// filePath is where a model file lives: <models>/<dest> for a CUDA server's models, else <home>/models/<dest>.
func (im Image) filePath(f File) string {
	if im.Models != "" {
		return filepath.Join(im.Models, f.LocalName())
	}
	return filepath.Join(im.Home, "models", f.LocalName())
}

// defaultImageModel is what a server makes pictures with when the request names none (else its first picture model).
const defaultImageModel = "klein"

// variantKey is the registry key a server running engine uses for key (see Chat.Variants).
func (r *Registry) variantKey(key, engine string) string {
	if v := r.Chat[key].Variants[engine]; v != "" {
		return v
	}
	return key
}

// isVariant reports whether another model names key as its build for some engine (so key is not listed on its own).
func (r *Registry) isVariant(key string) bool {
	for _, c := range r.Chat {
		for _, v := range c.Variants {
			if v == key {
				return true
			}
		}
	}
	return false
}

// canonical maps a name a user or client sends (registry key or OpenCode id) to the registry chat key.
func (r *Registry) canonical(name string) (string, bool) {
	if _, ok := r.Chat[name]; ok {
		return name, true
	}
	for _, k := range sortedKeys(r.Chat) {
		if id := r.Chat[k].OpencodeID; id != "" && id == name {
			return k, true
		}
	}
	return "", false
}

// gpuOK: the model runs on a server with this GPU.
func (c Chat) gpuOK(gpu string) bool { return c.NeedsGPU == "" || c.NeedsGPU == gpu }

// serverRun resolves a chat model name for a server with this engine and GPU: the name, then the build that
// engine runs (uncensored -> uncensored-gsq on strata), then the run settings.
func (r *Registry) serverRun(name, engine, gpu string) (Run, error) {
	key, ok := r.canonical(name)
	if !ok {
		return Run{}, fmt.Errorf("unknown chat model %q (%s)", name, strings.Join(sortedKeys(r.Chat), ", "))
	}
	run, err := r.Run(r.variantKey(key, engine), engine)
	if err != nil {
		return Run{}, err
	}
	if !run.Chat.gpuOK(gpu) {
		return Run{}, fmt.Errorf("%s needs a %s GPU; this server has %s", key, run.Chat.NeedsGPU, gpu)
	}
	return run, nil
}

// imageRunnable: a server with this GPU can make this model's pictures. Mac models (metal) use the ComfyUI in
// Home, the others the lai-managed install with the models directory.
func (im Image) imageRunnable(gpu string) bool {
	return im.Workflow != "" && (gpu == "metal") == (im.Models == "")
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
