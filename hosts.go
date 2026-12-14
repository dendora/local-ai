package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/BurntSushi/toml"
)

// Client side: the servers `lai` talks to, ~/.config/lai/hosts.toml.
//
//	default = "gpu-box"
//	[hosts.gpu-box]
//	url = "http://192.168.1.20:15240"
//
// Names are the user's own labels. Without the file the one host is `local` (this machine's own server).

const (
	localHostName = "local"
	hostEnv       = "LAI_HOST"
)

// localURL is where a server listens by default.
var localURL = fmt.Sprintf("http://127.0.0.1:%d", portChat)

// ownServerURL is where this machine's own server answers: host.toml's listen address when it has one
// (a server on the tailnet or a LAN address does not answer on 127.0.0.1), else localURL.
func ownServerURL(home string, tailnet func() (string, error)) string {
	h, err := LoadHost(home)
	if err != nil || h.Listen == "" {
		return localURL
	}
	addr, err := listenAddr(h.Listen, tailnet)
	if err != nil {
		return localURL
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return localURL
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1" // 0.0.0.0 / :: listens on loopback too
	}
	return "http://" + net.JoinHostPort(host, port)
}

// HostEntry is one server a client can talk to.
type HostEntry struct {
	Name string
	URL  string
}

// HostSet is the content of hosts.toml, in file order.
type HostSet struct {
	List     []HostEntry
	Default  string // a name in List; "" means the first
	FromFile bool   // false: no hosts.toml, List is the implicit local host
}

func hostsPath(home string) string { return filepath.Join(home, ".config", "lai", "hosts.toml") }

var hostNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// parseHostURL checks a server address and returns it without a trailing slash.
func parseHostURL(s string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%q is not a server address like http://host:%d", s, portChat)
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// LoadHosts reads hosts.toml; no file (or no hosts in it) gives the implicit local host.
func LoadHosts(home string) (HostSet, error) {
	implicit := HostSet{List: []HostEntry{{localHostName, ownServerURL(home, tailscaleIP)}}}
	b, err := os.ReadFile(hostsPath(home))
	if os.IsNotExist(err) {
		return implicit, nil
	}
	if err != nil {
		return implicit, err
	}
	var f struct {
		Default string `toml:"default"`
		Hosts   map[string]struct {
			URL string `toml:"url"`
		} `toml:"hosts"`
	}
	meta, err := toml.Decode(string(b), &f)
	if err != nil {
		return implicit, fmt.Errorf("hosts.toml: %w", err)
	}
	set := HostSet{Default: f.Default, FromFile: true}
	seen := map[string]bool{}
	for _, k := range meta.Keys() { // the map has no order; the keys do (file order)
		if len(k) >= 2 && k[0] == "hosts" && !seen[k[1]] {
			seen[k[1]] = true
			h := f.Hosts[k[1]]
			if !hostNameRe.MatchString(k[1]) {
				return implicit, fmt.Errorf("hosts.toml: host name %q: use letters, digits, . _ -", k[1])
			}
			u, err := parseHostURL(h.URL)
			if err != nil {
				return implicit, fmt.Errorf("hosts.toml: host %s: %w", k[1], err)
			}
			set.List = append(set.List, HostEntry{k[1], u})
		}
	}
	if len(set.List) == 0 {
		return implicit, nil
	}
	if set.Default != "" && !set.has(set.Default) {
		return implicit, fmt.Errorf("hosts.toml: default %q is not one of the hosts (%s)", set.Default, set.names())
	}
	return set, nil
}

func (s HostSet) has(name string) bool {
	for _, h := range s.List {
		if h.Name == name {
			return true
		}
	}
	return false
}

func (s HostSet) names() string {
	var n []string
	for _, h := range s.List {
		n = append(n, h.Name)
	}
	return strings.Join(n, ", ")
}

// Save writes hosts.toml; with no hosts it removes the file (back to the implicit local host).
func (s HostSet) Save(home string) error {
	p := hostsPath(home)
	if len(s.List) == 0 {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	var b strings.Builder
	if s.Default != "" {
		fmt.Fprintf(&b, "default = %q\n", s.Default)
	}
	for _, h := range s.List {
		fmt.Fprintf(&b, "\n[hosts.%s]\nurl = %q\n", h.Name, h.URL)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(b.String()), 0o644)
}

// defaultEntry is the default host: the one named in the file, else the first.
func (s HostSet) defaultEntry() HostEntry {
	for _, h := range s.List {
		if h.Name == s.Default {
			return h
		}
	}
	return s.List[0]
}

// find resolves what -H or LAI_HOST holds: a host name, or a server address (http://...).
func (s HostSet) find(sel string) (HostEntry, error) {
	for _, h := range s.List {
		if h.Name == sel {
			return h, nil
		}
	}
	if strings.Contains(sel, "://") {
		u, err := parseHostURL(sel)
		if err != nil {
			return HostEntry{}, err
		}
		return HostEntry{u, u}, nil
	}
	return HostEntry{}, fmt.Errorf("unknown host %q (%s); add it: lai host add %s <url>", sel, s.names(), sel)
}

// explicit is the host the user named for this command: -H, else LAI_HOST; ok is false when neither is set.
func (s HostSet) explicit(flagValue string) (HostEntry, bool, error) {
	sel := flagValue
	if sel == "" {
		sel = os.Getenv(hostEnv)
	}
	if sel == "" {
		return HostEntry{}, false, nil
	}
	h, err := s.find(sel)
	return h, true, err
}

// --- talking to a host

// offlineError is a host that did not answer at all (nothing listening, unreachable, no such name).
type offlineError struct{ err error }

func (e offlineError) Error() string { return "offline" }
func (e offlineError) Unwrap() error { return e.err }

// serverError is an answer with a non-2xx status.
type serverError struct {
	msg  string
	code int
}

func (e serverError) Error() string { return fmt.Sprintf("%s (HTTP %d)", e.msg, e.code) }

func isOffline(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// hostErr prefixes an error with the host's name: one line, "gpu-box: offline".
func hostErr(h HostEntry, err error) error {
	if err == nil {
		return nil
	}
	var off offlineError
	if errors.As(err, &off) {
		return fmt.Errorf("%s: offline", h.Name)
	}
	return fmt.Errorf("%s: %w", h.Name, err)
}

// fetchModels asks a host what it can run (GET /lai/models).
func fetchModels(h HostEntry) ([]ModelInfo, error) {
	var v struct{ Models []ModelInfo }
	if err := call(&http.Client{Timeout: 10 * time.Second}, "GET", h.URL+"/lai/models", nil, &v); err != nil {
		var se serverError
		if errors.As(err, &se) && se.code == http.StatusNotFound {
			return nil, errors.New("online but too old for this lai (update lai there)")
		}
		return nil, err
	}
	return v.Models, nil
}

// pickHost chooses the host for a command that needs a model: the one named with -H or LAI_HOST; else the
// default host if it has the model (runnable there and downloaded); else the first host in file order that has it.
// has says whether a host's models contain it, canRun whether the host could once it pulled it.
// Offline hosts are skipped with one line each on warn; with none left the error names them and who could pull it.
func pickHost(set HostSet, flagValue, what string, has, canRun func([]ModelInfo) bool, fetch func(HostEntry) ([]ModelInfo, error), warn io.Writer) (HostEntry, error) {
	if h, ok, err := set.explicit(flagValue); ok || err != nil {
		return h, err
	}
	d := set.defaultEntry()
	order := []HostEntry{d}
	for _, h := range set.List {
		if h != d {
			order = append(order, h)
		}
	}
	var pull, offline []string
	var skipped bytes.Buffer // offline hosts passed over; said only when another host then serves, else the error names them
	for _, h := range order {
		ms, err := fetch(h)
		if err != nil {
			offline = append(offline, h.Name)
			fmt.Fprintln(&skipped, "lai:", hostErr(h, err))
			continue
		}
		if has(ms) {
			io.Copy(warn, &skipped)
			return h, nil
		}
		if canRun(ms) {
			pull = append(pull, h.Name)
		}
	}
	switch {
	case len(pull) > 0:
		return HostEntry{}, fmt.Errorf("no host has %s downloaded; %s can run it: lai pull %s -H %s", what, strings.Join(pull, ", "), what, pull[0])
	case len(offline) == len(order):
		return HostEntry{}, fmt.Errorf("no host answered (%s): start a server (lai server) or check lai host ls", strings.Join(offline, ", "))
	case len(offline) > 0:
		return HostEntry{}, fmt.Errorf("no online host can run %s (offline: %s)", what, strings.Join(offline, ", "))
	}
	return HostEntry{}, fmt.Errorf("no host can run %s", what)
}

// modelPicker builds the has/canRun pair for one model name (a registry key or "" for any picture model).
func modelPicker(name string, kind string) (has, canRun func([]ModelInfo) bool) {
	match := func(m ModelInfo) bool {
		if name == "" {
			return m.Kind == kind
		}
		return m.Key == name
	}
	has = func(ms []ModelInfo) bool {
		for _, m := range ms {
			if match(m) && m.Downloaded {
				return true
			}
		}
		return false
	}
	canRun = func(ms []ModelInfo) bool {
		for _, m := range ms {
			if match(m) {
				return true
			}
		}
		return false
	}
	return has, canRun
}

// hostFlag adds -H to a command's flags.
func hostFlag(fs *flag.FlagSet) *string {
	return fs.String("H", "", "host: a name from lai host ls or a server address (default: $"+hostEnv+", else the default host)")
}

// modelHost picks the host for a command about one model (name "" with kind: any model of that kind).
func modelHost(home, flagValue, name, kind string) (HostEntry, error) {
	set, err := LoadHosts(home)
	if err != nil {
		return HostEntry{}, err
	}
	has, canRun := modelPicker(name, kind)
	what := name
	if what == "" {
		what = "a " + kind + " model"
	}
	return pickHost(set, flagValue, what, has, canRun, fetchModels, os.Stderr)
}

// plainHost is the host for a command without a model: -H, LAI_HOST, else the default host.
func plainHost(home, flagValue string) (HostEntry, error) {
	set, err := LoadHosts(home)
	if err != nil {
		return HostEntry{}, err
	}
	if h, ok, err := set.explicit(flagValue); ok || err != nil {
		return h, err
	}
	return set.defaultEntry(), nil
}

// --- lai host

func runHost(reg *Registry, home string, args []string) error {
	const usage = "usage: lai host ls | add <name> <url> | rm <name> | use <name>"
	if len(args) == 0 {
		return errors.New(usage)
	}
	set, err := LoadHosts(home)
	if err != nil {
		return err
	}
	switch args[0] {
	case "ls":
		if len(args) != 1 {
			return errors.New(usage)
		}
		return listHosts(os.Stdout, set)
	case "add":
		if len(args) != 3 {
			return errors.New(usage)
		}
		return hostAdd(home, set, args[1], args[2], os.Stdout)
	case "rm":
		if len(args) != 2 {
			return errors.New(usage)
		}
		return hostRm(home, set, args[1])
	case "use":
		if len(args) != 2 {
			return errors.New(usage)
		}
		return hostUse(home, set, args[1])
	}
	return errors.New(usage)
}

func hostAdd(home string, set HostSet, name, rawURL string, out io.Writer) error {
	if !hostNameRe.MatchString(name) {
		return fmt.Errorf("host name %q: use letters, digits, . _ -", name)
	}
	u, err := parseHostURL(rawURL)
	if err != nil {
		return err
	}
	if !set.FromFile {
		set.List = nil // the implicit local host is not kept: the file lists exactly what you add
	}
	if set.has(name) {
		return fmt.Errorf("host %s exists (lai host rm %s first)", name, name)
	}
	set.List = append(set.List, HostEntry{name, u})
	if set.Default == "" {
		set.Default = name
	}
	if err := set.Save(home); err != nil {
		return err
	}
	fmt.Fprintf(out, "added %s -> %s\n", name, u)
	return nil
}

func hostRm(home string, set HostSet, name string) error {
	if !set.FromFile || !set.has(name) {
		return fmt.Errorf("unknown host %q (%s)", name, set.names())
	}
	var rest []HostEntry
	for _, h := range set.List {
		if h.Name != name {
			rest = append(rest, h)
		}
	}
	set.List = rest
	if set.Default == name {
		set.Default = ""
	}
	return set.Save(home)
}

func hostUse(home string, set HostSet, name string) error {
	if !set.has(name) {
		return fmt.Errorf("unknown host %q (%s)", name, set.names())
	}
	set.Default = name
	return set.Save(home)
}

// listHosts is `lai host ls`: name, address, online, what is loaded, which is the default.
func listHosts(w io.Writer, set HostSet) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tURL\tONLINE\tLOADED\tDEFAULT")
	d := set.defaultEntry()
	for _, h := range set.List {
		online, loaded := "no", "-"
		var st Status
		if err := call(&http.Client{Timeout: 5 * time.Second}, "GET", h.URL+"/lai/status", nil, &st); err == nil {
			online = "yes"
			switch {
			case st.Kind == kindImage && st.State == stReady:
				loaded = "image"
			case st.Model != "" && st.State == stReady:
				loaded = st.Model
			}
		}
		def := ""
		if h == d {
			def = "yes"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", h.Name, h.URL, online, loaded, def)
	}
	return tw.Flush()
}
