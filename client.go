package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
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

// call sends one request to a server; a non-2xx answer becomes a serverError with the {"error": ...} text,
// a server that does not answer an offlineError.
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
		return reach(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		return answerError(resp.StatusCode, data)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// reach turns a request error into an offlineError when nothing answered.
func reach(err error) error {
	if isOffline(err) {
		return offlineError{err}
	}
	return err
}

// answerError is the server's {"error": ...} text for a non-2xx status.
func answerError(code int, body []byte) error {
	var e struct{ Error string }
	if json.Unmarshal(body, &e) == nil && e.Error != "" {
		return serverError{e.Error, code}
	}
	return serverError{"server answered", code}
}

// chatModel resolves what the user typed to a registry chat key (a key or an OpenCode id).
func chatModel(reg *Registry, name string) (string, error) {
	if k, ok := reg.canonical(name); ok {
		return k, nil
	}
	if _, img := reg.Image[name]; img {
		return "", fmt.Errorf("%s is an image model: lai img \"prompt\" --model %s", name, name)
	}
	_, err := reg.Run(name, "")
	return "", err
}

func runLoad(reg *Registry, home string, args []string) error {
	fs := flag.NewFlagSet("load", flag.ContinueOnError)
	engine := fs.String("engine", "", "engine on the server: "+engineList()+" (default: the server's host.toml)")
	h := hostFlag(fs)
	pos, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: lai load <model> [--engine E] [-H host]")
	}
	key, err := chatModel(reg, pos[0])
	if err != nil {
		return err
	}
	host, err := modelHost(home, *h, key, kindChat)
	if err != nil {
		return err
	}
	var st Status
	fmt.Printf("loading %s on %s ...\n", key, host.Name)
	c := &http.Client{Timeout: loadTimeout}
	if err := call(c, "POST", host.URL+"/lai/load", map[string]string{"model": key, "engine": *engine}, &st); err != nil {
		return hostErr(host, err)
	}
	fmt.Printf("%s (%s) is %s\n", st.Model, st.Engine, st.State)
	return nil
}

func runUnload(reg *Registry, home string, args []string) error {
	fs := flag.NewFlagSet("unload", flag.ContinueOnError)
	h := hostFlag(fs)
	pos, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return fmt.Errorf("usage: lai unload [-H host]")
	}
	host, err := plainHost(home, *h)
	if err != nil {
		return err
	}
	var st Status
	if err := call(&http.Client{Timeout: time.Minute}, "POST", host.URL+"/lai/unload", nil, &st); err != nil {
		return hostErr(host, err)
	}
	fmt.Printf("%s: unloaded, %s\n", host.Name, st.State)
	return nil
}

func printStatus(w io.Writer, h HostEntry, st Status) {
	fmt.Fprintf(w, "%-13s %s\nstate:        %s\n", h.Name+":", h.URL, st.State)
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

// runStatus is `lai status`: every host (or the one named with -H); one that does not answer is one line.
func runStatus(reg *Registry, home string, args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	h := hostFlag(fs)
	pos, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return fmt.Errorf("usage: lai status [-H host]")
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
	printAllStatus(os.Stdout, hosts)
	return nil
}

func printAllStatus(w io.Writer, hosts []HostEntry) {
	for i, h := range hosts {
		if i > 0 {
			fmt.Fprintln(w)
		}
		var st Status
		if err := call(&http.Client{Timeout: 10 * time.Second}, "GET", h.URL+"/lai/status", nil, &st); err != nil {
			fmt.Fprintln(w, hostErr(h, err))
			continue
		}
		printStatus(w, h, st)
	}
}

// runBench times a chat model (tok/s) or a picture model (s/image) on the host that has it.
func runBench(reg *Registry, home string, args []string) error {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	h := hostFlag(fs)
	pos, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: lai bench <model> [-H host]")
	}
	if im, isImage := reg.Image[pos[0]]; isImage {
		host, err := modelHost(home, *h, pos[0], kindImage)
		if err != nil {
			return err
		}
		return hostErr(host, benchImage(host, pos[0], im))
	}
	key, err := chatModel(reg, pos[0])
	if err != nil {
		return err
	}
	host, err := modelHost(home, *h, key, kindChat)
	if err != nil {
		return err
	}
	var sum float64
	for i := 1; i <= 3; i++ { // the first request auto-loads the model
		tps, err := benchChat(host.URL, key, loadTimeout)
		if err != nil {
			return hostErr(host, err)
		}
		fmt.Printf("run %d: %.1f tok/s\n", i, tps)
		sum += tps
	}
	fmt.Printf("%s on %s: %.1f tok/s average\n", key, host.Name, sum/3)
	return nil
}

// runPull is `lai pull <model> [-H host]`: the host downloads and verifies the files on its own disk and streams
// the progress back. Without -H the default host pulls.
func runPull(reg *Registry, home string, args []string) error {
	fs := flag.NewFlagSet("pull", flag.ContinueOnError)
	h := hostFlag(fs)
	pos, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: lai pull <model> [-H host]")
	}
	name := pos[0]
	if _, isImage := reg.Image[name]; !isImage {
		if name, err = chatModel(reg, name); err != nil {
			return err
		}
	}
	host, err := plainHost(home, *h)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]string{"model": name})
	resp, err := (&http.Client{}).Post(host.URL+"/lai/pull", "application/json", bytes.NewReader(body))
	if err != nil {
		return hostErr(host, reach(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return hostErr(host, answerError(resp.StatusCode, b))
	}
	return hostErr(host, printPull(resp.Body, os.Stdout, os.Stderr))
}

// printPull prints the NDJSON progress lines of POST /lai/pull; the stream's own error becomes the result.
func printPull(r io.Reader, out, info io.Writer) error {
	rd := bufio.NewReaderSize(r, 64<<10)
	finished := false
	for {
		line, err := rd.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var ev PullEvent
			if json.Unmarshal(line, &ev) != nil {
				return fmt.Errorf("bad progress line %.80q", line)
			}
			switch {
			case ev.Error != "":
				return errors.New(ev.Error)
			case ev.Status == pullDone:
				finished = true
			default:
				ev.print(out, info)
			}
		}
		if err != nil {
			if err != io.EOF {
				return err
			}
			break
		}
	}
	if !finished {
		return errors.New("the connection ended before the pull finished (run it again to resume)")
	}
	return nil
}

func (ev PullEvent) print(out, info io.Writer) {
	switch ev.Status {
	case pullVerifying:
		fmt.Fprintf(out, "%s: verifying\n", ev.File)
	case pullOK:
		fmt.Fprintf(out, "%s: ok\n", ev.File)
	case pullLinked:
		fmt.Fprintf(out, "%s: linked from %s, sha256 ok\n", ev.File, ev.Note)
	case pullDownloaded:
		fmt.Fprintf(out, "\n%s: downloaded, sha256 ok\n", ev.File)
	case pullProgress:
		fmt.Fprintf(info, "\r%s: %.1f / %.1f GB", ev.File, gb(ev.Done), gb(ev.Total))
	case pullRetry:
		fmt.Fprintf(info, "\n%s: %s\n", ev.File, strings.TrimSpace(ev.Note))
	}
}
