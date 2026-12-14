package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"
)

// ModelInfo is one entry of GET /lai/models: a registry key this server can run, and what it holds.
type ModelInfo struct {
	Key        string `json:"key"`
	Kind       string `json:"kind"` // chat or image
	Downloaded bool   `json:"downloaded"`
	Loaded     bool   `json:"loaded"`
	Engine     string `json:"engine,omitempty"` // chat: the engine it runs on here
}

// serverModels lists what this server can run (chat models with settings for a PC engine, picture models it
// makes), whether their files are on disk (only the files that engine needs) and which one is loaded.
func serverModels(reg *Registry, host Host, st Status) []ModelInfo {
	var out []ModelInfo
	for _, k := range sortedKeys(reg.Chat) {
		run, ok := reg.pcRun(k, host.Engine)
		if !ok {
			continue
		}
		have, total := countFiles(run.files())
		out = append(out, ModelInfo{Key: k, Kind: kindChat, Downloaded: have == total, Engine: run.Engine,
			Loaded: st.State == stReady && st.Kind == kindChat && st.Model == k})
	}
	for _, k := range sortedKeys(reg.Image) {
		im := reg.Image[k]
		if !im.serverImage() {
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

func fileState(paths []string) string {
	have, total := countFiles(paths)
	switch {
	case have == total:
		return "downloaded"
	case have > 0:
		return fmt.Sprintf("partial (%d/%d files)", have, total)
	}
	return "not downloaded"
}

// hereFiles are the files `key` needs on this machine, ok=false when it does not run here.
// Mac: llamacpp chat models and the Mac's ComfyUI models. Anywhere else (the PC): models with PC
// engine settings and the picture models lai server makes.
func (reg *Registry) hereFiles(key string, mac bool, hostEngine string) ([]string, bool) {
	if im, ok := reg.Image[key]; ok {
		if im.serverImage() == mac {
			return nil, false
		}
		var paths []string
		for _, f := range im.Files {
			paths = append(paths, im.filePath(f))
		}
		return paths, true
	}
	if mac {
		if !reg.runsOnMac(key) {
			return nil, false
		}
		run, err := reg.Run(key, "llamacpp")
		return run.files(), err == nil
	}
	if !reg.Chat[key].ownPC() {
		return nil, false
	}
	run, ok := reg.pcRun(key, hostEngine)
	return run.files(), ok
}

// todoModels lists, in registry order, the models this machine still has to pull.
func (reg *Registry) todoModels(mac bool, hostEngine string) []string {
	var out []string
	for _, it := range reg.Items() {
		if paths, ok := reg.hereFiles(it.Key, mac, hostEngine); ok {
			if have, total := countFiles(paths); have < total {
				out = append(out, it.Key)
			}
		}
	}
	return out
}

// fetchPCModels asks the server what it has; the second result is "" or the note to print under the table.
func fetchPCModels(server string) (map[string]ModelInfo, string) {
	var v struct{ Models []ModelInfo }
	if err := call(&http.Client{Timeout: 10 * time.Second}, "GET", server+"/lai/models", nil, &v); err != nil {
		if strings.Contains(err.Error(), "HTTP 404") {
			return nil, "pc: online but too old for lai models (update lai there)"
		}
		return nil, "pc: offline"
	}
	m := map[string]ModelInfo{}
	for _, mi := range v.Models {
		m[mi.Key] = mi
	}
	return m, ""
}

func runModels(reg *Registry, home string, args []string) error {
	host, err := LoadHost(home)
	if err != nil {
		return err
	}
	server, _ := pickServer(host, args)
	var pc map[string]ModelInfo
	note := ""
	if server != "" {
		pc, note = fetchPCModels(server)
	}
	printModels(os.Stdout, reg, host, server != "", pc, note, runtime.GOOS == "darwin")
	return nil
}

// printModels writes the table: where each model runs, what this machine and the PC have, how OpenCode names it.
// pc is nil when the PC is not asked (hasServer false) or did not answer (note says why).
func printModels(w io.Writer, reg *Registry, host Host, hasServer bool, pc map[string]ModelInfo, note string, mac bool) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "MODEL\tKIND\tRUNS ON\tHERE\tPC\tOPENCODE")
	var keys []string
	for _, k := range sortedKeys(reg.Chat) {
		if !reg.pcTarget(k) { // a PC build named by another model shows up under that name
			keys = append(keys, k)
		}
	}
	keys = append(keys, sortedKeys(reg.Image)...)
	for _, k := range keys {
		kind, runs := "image", []string{}
		if _, ok := reg.Chat[k]; ok {
			kind = "chat"
		}
		if reg.runsOnMac(k) {
			runs = append(runs, "mac")
		}
		if reg.runsOnPC(k) {
			runs = append(runs, "pc")
		}
		here := "-"
		if paths, ok := reg.hereFiles(k, mac, host.Engine); ok {
			here = fileState(paths)
		} else if kind == "chat" && !mac && reg.Chat[k].PC != "" { // the PC itself: the name runs its build
			if paths, ok := reg.hereFiles(reg.Chat[k].PC, false, host.Engine); ok {
				here = fileState(paths)
			}
		}
		pcCol := "-"
		if hasServer && reg.runsOnPC(k) {
			pcCol = "?"
			if mi, ok := pc[reg.pcKey(k)]; ok {
				pcCol = "not downloaded"
				if mi.Downloaded {
					pcCol = "downloaded"
				}
				if mi.Loaded {
					pcCol = "ready (loaded)"
				}
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", k, kind, strings.Join(runs, ", "), here, pcCol, strings.Join(opencodeCol(reg, k), ", "))
	}
	tw.Flush()
	if note != "" {
		fmt.Fprintln(w, note)
	}
}

// opencodeCol is how a model is reached: the OpenCode ids lai setup writes, or the lai img line for pictures.
func opencodeCol(reg *Registry, k string) []string {
	var out []string
	if c, ok := reg.Chat[k]; ok {
		if reg.runsOnMac(k) && c.OpencodeID != "" {
			out = append(out, "local/"+c.OpencodeID)
		}
		if reg.runsOnPC(k) {
			id := c.OpencodeID
			if id == "" {
				id = k
			}
			s := "pc/" + id
			if reg.Chat[reg.pcKey(k)].Engines["strata"].Vision {
				s += " (+images)"
			}
			out = append(out, s)
		}
		return out
	}
	im := reg.Image[k]
	switch {
	case !im.serverImage():
		out = append(out, "lai img --local")
	case k == defaultImageModel:
		out = append(out, "lai img (default on pc)")
	default:
		out = append(out, "lai img --model "+k)
	}
	return out
}
