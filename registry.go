package main

import (
	_ "embed"
	"fmt"
	"os"
	"path"
	"path/filepath"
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
	Drafter    string `toml:"drafter"`
	OpencodeID string `toml:"opencode_id"`
}

type Drafter struct {
	Dir  string   `toml:"dir"`
	File File     `toml:"file"`
	Args []string `toml:"args"`
}

type Image struct {
	Name     string `toml:"name"`
	Home     string `toml:"home"`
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
	for k, c := range r.Chat {
		c.Dir = expand(c.Dir, home)
		r.Chat[k] = c
	}
	for k, d := range r.Drafters {
		d.Dir = expand(d.Dir, home)
		r.Drafters[k] = d
	}
	for k, i := range r.Image {
		i.Home = expand(i.Home, home)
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

func (r *Registry) ChatModel(name string) (Chat, Drafter, error) {
	c, ok := r.Chat[name]
	if !ok {
		return c, Drafter{}, fmt.Errorf("unknown chat model %q (%s)", name, strings.Join(sortedKeys(r.Chat), ", "))
	}
	d, ok := r.Drafters[c.Drafter]
	if !ok {
		return c, d, fmt.Errorf("chat model %q: unknown drafter %q", name, c.Drafter)
	}
	return c, d, nil
}

// Items lists every model (chat first, then image), sorted by key within each kind.
func (r *Registry) Items() []Item {
	var items []Item
	for _, k := range sortedKeys(r.Chat) {
		c := r.Chat[k]
		it := Item{Key: k, Name: c.Name}
		for i, f := range c.Files {
			it.Files = append(it.Files, LocalFile{c.paths()[i], f})
		}
		if d, ok := r.Drafters[c.Drafter]; ok {
			it.Files = append(it.Files, LocalFile{filepath.Join(d.Dir, d.File.LocalName()), d.File})
		}
		items = append(items, it)
	}
	for _, k := range sortedKeys(r.Image) {
		im := r.Image[k]
		it := Item{Key: k, Name: im.Name}
		for _, f := range im.Files {
			it.Files = append(it.Files, LocalFile{filepath.Join(im.Home, "models", f.LocalName()), f})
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
