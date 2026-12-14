package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// loadTimeout covers a cold Strata start (about 2 min) with room to spare.
const loadTimeout = 12 * time.Minute

// pickServer strips --local from args and returns the server to talk to ("" = run locally).
func pickServer(host Host, args []string) (string, []string) {
	local := false
	var rest []string
	for i, a := range args {
		if a == "--" { // everything after is for the engine
			rest = append(rest, args[i:]...)
			break
		}
		if a == "--local" || a == "-local" {
			local = true
			continue
		}
		rest = append(rest, a)
	}
	if local {
		return "", rest
	}
	return host.Server, rest
}

type localFn func(reg *Registry, home string, args []string) error
type remoteFn func(server string, reg *Registry, args []string) error

// routed runs remote when host.toml has a server (and no --local), else local.
func routed(local localFn, remote remoteFn) localFn {
	return func(reg *Registry, home string, args []string) error {
		host, err := LoadHost(home)
		if err != nil {
			return err
		}
		server, rest := pickServer(host, args)
		if server == "" {
			return local(reg, home, rest)
		}
		return remote(server, reg, rest)
	}
}

// remoteOnly is for commands that exist only against a server (load, unload).
func remoteOnly(name string, remote remoteFn) localFn {
	return func(reg *Registry, home string, args []string) error {
		host, err := LoadHost(home)
		if err != nil {
			return err
		}
		server, rest := pickServer(host, args)
		if server == "" {
			return fmt.Errorf("lai %s needs a lai server: set server = \"http://host:%d\" in %s (not with --local)", name, portChat, hostPath(home))
		}
		return remote(server, reg, rest)
	}
}

// call sends one request to the server; a non-2xx answer becomes its {"error": ...} text.
func call(c *http.Client, method, url string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		var e struct{ Error string }
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			return fmt.Errorf("server: %s (HTTP %d)", e.Error, resp.StatusCode)
		}
		return fmt.Errorf("server: HTTP %d", resp.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

func remoteLoad(server string, reg *Registry, args []string) error {
	fs := flag.NewFlagSet("load", flag.ContinueOnError)
	engine := fs.String("engine", "", "engine on the server: "+engineList()+" (default: the server's host.toml)")
	pos, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: lai load <model> [--engine E] [--local]")
	}
	if _, ok := reg.Chat[pos[0]]; !ok {
		_, err := reg.Run(pos[0], "")
		return err
	}
	var st Status
	fmt.Printf("loading %s on %s ...\n", pos[0], server)
	c := &http.Client{Timeout: loadTimeout}
	if err := call(c, "POST", server+"/lai/load", map[string]string{"model": pos[0], "engine": *engine}, &st); err != nil {
		return err
	}
	fmt.Printf("%s (%s) is %s\n", st.Model, st.Engine, st.State)
	return nil
}

func remoteUnload(server string, reg *Registry, args []string) error {
	var st Status
	if err := call(&http.Client{Timeout: time.Minute}, "POST", server+"/lai/unload", nil, &st); err != nil {
		return err
	}
	fmt.Println("unloaded:", st.State)
	return nil
}

func remoteStatus(server string, reg *Registry, args []string) error {
	var st Status
	if err := call(&http.Client{Timeout: 10 * time.Second}, "GET", server+"/lai/status", nil, &st); err != nil {
		return err
	}
	printStatus(os.Stdout, server, st)
	return nil
}

func printStatus(w io.Writer, server string, st Status) {
	fmt.Fprintf(w, "server:       %s\nstate:        %s\n", server, st.State)
	if st.Kind == kindImage {
		fmt.Fprintf(w, "holds the GPU: image (ComfyUI)\n")
	} else if st.Model != "" {
		fmt.Fprintf(w, "model:        %s (%s)\n", st.Model, st.Engine)
	}
	if st.Since != nil {
		fmt.Fprintf(w, "loaded since: %s\n", st.Since.Local().Format("15:04:05"))
	}
	if st.LastRequest != nil {
		fmt.Fprintf(w, "last request: %s\n", st.LastRequest.Local().Format("15:04:05"))
	}
	fmt.Fprintf(w, "in flight:    %d\nidle unload:  after %d min\n", st.InFlight, st.IdleMinutes)
	if st.Error != "" {
		fmt.Fprintf(w, "last error:   %s\n", st.Error)
	}
	if st.FreeVRAMMB != nil {
		fmt.Fprintf(w, "free VRAM:    %d MB\n", *st.FreeVRAMMB)
	}
	if st.FreeMemory != "" {
		fmt.Fprintf(w, "free memory:  %s\n", st.FreeMemory)
	}
}

// remoteBench times a chat model on the server; the first request auto-loads it.
func remoteBench(server string, reg *Registry, args []string) error {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	fs.String("engine", "", "ignored with a server (use lai load --engine)")
	pos, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: lai bench <model> [--local]")
	}
	if _, ok := reg.Chat[pos[0]]; !ok {
		if im, isImage := reg.Image[pos[0]]; isImage {
			if im.serverImage() {
				return benchImage(server, pos[0], im)
			}
			return fmt.Errorf("%s is an image model: it runs on this Mac, use lai bench %s --local", pos[0], pos[0])
		}
		_, err := reg.Run(pos[0], "")
		return err
	}
	var sum float64
	for i := 1; i <= 3; i++ {
		tps, err := benchChat(server, pos[0], loadTimeout)
		if err != nil {
			return err
		}
		fmt.Printf("run %d: %.1f tok/s\n", i, tps)
		sum += tps
	}
	fmt.Printf("%s on %s: %.1f tok/s average\n", pos[0], strings.TrimPrefix(server, "http://"), sum/3)
	return nil
}
