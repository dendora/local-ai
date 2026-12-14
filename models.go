package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"text/tabwriter"
)

// ModelInfo is one entry of GET /lai/models: a model this server can run (name = registry key), and what it holds.
type ModelInfo struct {
	Key        string `json:"key"`
	Kind       string `json:"kind"` // chat or image
	Downloaded bool   `json:"downloaded"`
	Loaded     bool   `json:"loaded"`
	Engine     string `json:"engine,omitempty"` // chat: the engine it runs on here
	Vision     bool   `json:"vision,omitempty"` // chat: the engine reads pictures
}

// serverModels lists what a server with this engine and GPU can run: chat models with settings for its engine
// (under the name that engine resolves, e.g. uncensored for the strata build uncensored-gsq), picture models
// whose ComfyUI layout it has; whether their files are on disk (only the files that engine needs) and which
// one is loaded.
func serverModels(reg *Registry, host Host, st Status) []ModelInfo {
	var out []ModelInfo
	for _, k := range sortedKeys(reg.Chat) {
		if reg.isVariant(k) { // a build another model names: it shows up under that name
			continue
		}
		run, err := reg.serverRun(k, host.Engine, host.GPU)
		if err != nil {
			continue
		}
		have, total := countFiles(run.files())
		out = append(out, ModelInfo{Key: k, Kind: kindChat, Downloaded: have == total, Engine: run.Engine, Vision: run.Cfg.Vision,
			Loaded: st.State == stReady && st.Kind == kindChat && st.Model == run.Key})
	}
	for _, k := range sortedKeys(reg.Image) {
		im := reg.Image[k]
		if !im.imageRunnable(host.GPU) {
			continue
		}
		var paths []string
		for _, f := range im.Files {
			paths = append(paths, im.filePath(f))
		}
		have, total := countFiles(paths)
		out = append(out, ModelInfo{Key: k, Kind: kindImage, Downloaded: have == total})
	}
	return out
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"models": serverModels(s.Reg, s.Host, s.M.Status())})
}

func countFiles(paths []string) (have, total int) {
	for _, p := range paths {
		if exists(p) {
			have++
		}
	}
	return have, len(paths)
}

// hostModels is what one host answered to GET /lai/models.
type hostModels struct {
	Host   HostEntry
	Models map[string]ModelInfo
	Err    error // not nil: the host did not answer
}

func fetchAll(hosts []HostEntry) []hostModels {
	out := make([]hostModels, len(hosts))
	var wg sync.WaitGroup
	for i, h := range hosts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = hostModels{Host: h}
			ms, err := fetchModels(h)
			if err != nil {
				out[i].Err = err
				return
			}
			out[i].Models = map[string]ModelInfo{}
			for _, m := range ms {
				out[i].Models[m.Key] = m
			}
		}()
	}
	wg.Wait()
	return out
}

// runModels is `lai models`: one row per model, one column per host.
func runModels(reg *Registry, home string, args []string) error {
	fs := flag.NewFlagSet("models", flag.ContinueOnError)
	h := hostFlag(fs)
	pos, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return fmt.Errorf("usage: lai models [-H host]")
	}
	set, err := LoadHosts(home)
	if err != nil {
		return err
	}
	hosts := set.List
	if one, ok, err := set.explicit(*h); err != nil {
		return err
	} else if ok {
		hosts = []HostEntry{one}
	}
	printModels(os.Stdout, reg, fetchAll(hosts))
	return nil
}

// offlineLine is the one line for a host that did not answer; a server on this machine gets the hint how to start one.
func offlineLine(r hostModels) string {
	var off offlineError
	if u, err := url.Parse(r.Host.URL); err == nil && errors.As(r.Err, &off) && isLoopback(u.Hostname()) {
		return fmt.Sprintf("%s: no server at %s: start one with: lai server", r.Host.Name, u.Host)
	}
	return hostErr(r.Host, r.Err).Error()
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// printModels writes the table: the model's kind, what each host has (ready = loaded, downloaded, not downloaded,
// - = it cannot run it, ? = the host did not answer) and how to reach it (the OpenCode ids lai setup writes, or the lai img line).
// Hosts that did not answer get one line under the table; when none answered there is no table.
func printModels(w io.Writer, reg *Registry, results []hostModels) {
	var notes []string
	online := 0
	for _, r := range results {
		if r.Err != nil {
			notes = append(notes, offlineLine(r))
		} else {
			online++
		}
	}
	if online > 0 {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		head := "MODEL\tKIND"
		for _, r := range results {
			head += "\t" + strings.ToUpper(r.Host.Name)
		}
		fmt.Fprintln(tw, head+"\tOPENCODE")
		var keys []string
		for _, k := range sortedKeys(reg.Chat) {
			if !reg.isVariant(k) {
				keys = append(keys, k)
			}
		}
		keys = append(keys, sortedKeys(reg.Image)...)
		for _, k := range keys {
			kind := "image"
			if _, ok := reg.Chat[k]; ok {
				kind = "chat"
			}
			row := k + "\t" + kind
			var reach []string
			for _, r := range results {
				cell := "-"
				mi, has := r.Models[k]
				switch {
				case r.Err != nil:
					cell = "?"
				case has && mi.Loaded:
					cell = "ready (loaded)"
				case has && mi.Downloaded:
					cell = "downloaded"
				case has:
					cell = "not downloaded"
				}
				row += "\t" + cell
				if has && kind == "chat" {
					id := reg.Chat[k].OpencodeID
					if id == "" {
						id = k
					}
					s := r.Host.Name + "/" + id
					if mi.Vision {
						s += " (+images)"
					}
					reach = append(reach, s)
				}
			}
			if kind == "image" {
				reach = []string{"lai img --model " + k}
			}
			fmt.Fprintf(tw, "%s\t%s\n", row, strings.Join(reach, ", "))
		}
		tw.Flush()
	}
	for _, n := range notes {
		fmt.Fprintln(w, n)
	}
}
