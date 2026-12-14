package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// gpuFreeMaxMB is the most GPU memory that may still be in use when one kind has stopped and the other starts.
const (
	gpuFreeMaxMB   = 1024 // the Windows desktop with a game or browser open holds 500–600 MiB (measured on the 4060)
	gpuFreeTimeout = 60 * time.Second
	imageTimeout   = 10 * time.Minute // one job, a cold model load included
)

// imagePollEvery is how often a running job's history is checked (shortened in tests).
var imagePollEvery = 250 * time.Millisecond

func comfyBase() string { return fmt.Sprintf("http://127.0.0.1:%d", portImage) }

// waitGPUFree polls used (MiB of GPU memory in use) until it is at most maxMB, or the timeout passes.
func waitGPUFree(used func() (int, error), maxMB int, timeout, every time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		mb, err := used()
		if err != nil {
			return fmt.Errorf("reading GPU memory: %w", err)
		}
		if mb <= maxMB {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("GPU still holds %d MiB %s after the other model stopped", mb, timeout)
		}
		time.Sleep(every)
	}
}

// --- ComfyUI process

// comfyProc is ComfyUI started by lai server.
type comfyProc struct {
	cmd  *exec.Cmd
	done chan struct{}
}

func (p *comfyProc) Done() <-chan struct{} { return p.done }
func (p *comfyProc) Stop() error           { return killTree(p.cmd, p.done) }

// comfyLaunch is how to start ComfyUI for this server: the program, its directory and arguments, and what to
// do first (write the model paths file).
type comfyLaunch struct {
	python, dir string
	args        []string
	prepare     func() error
	log         string // where its output goes
}

// comfyLaunchFor decides by the server's GPU: a Mac (metal) runs the ComfyUI in an image model's Home (~/ComfyUI,
// its .venv), listening on 127.0.0.1:portImage; the others the lai-managed install with the models directory.
func comfyLaunchFor(home string, reg *Registry, gpu string) (comfyLaunch, error) {
	l := comfyLaunch{log: filepath.Join(home, ".cache", "lai", "server.log")}
	if gpu == "metal" {
		var comfyHome string
		for _, k := range sortedKeys(reg.Image) {
			if im := reg.Image[k]; im.imageRunnable(gpu) && im.Home != "" {
				comfyHome = im.Home
				break
			}
		}
		l.python, l.dir = filepath.Join(comfyHome, ".venv", "bin", "python"), comfyHome
		if comfyHome == "" || !exists(l.python) || !exists(filepath.Join(comfyHome, "main.py")) {
			return l, fmt.Errorf("ComfyUI not set up at %s: run lai setup", comfyHome)
		}
		l.args = []string{"main.py", "--listen", "127.0.0.1", "--port", fmt.Sprint(portImage), "--disable-auto-launch"}
		return l, nil
	}
	pc := comfyPaths(home)
	if !exists(pc.python) || !exists(filepath.Join(pc.comfy, "main.py")) {
		return l, fmt.Errorf("ComfyUI not set up at %s: run lai setup --image", pc.root)
	}
	l.python, l.dir, l.prepare = pc.python, pc.comfy, pc.writeModelPaths
	l.args = []string{"main.py", "--listen", "127.0.0.1", "--port", fmt.Sprint(portImage),
		"--extra-model-paths-config", pc.yaml, "--output-directory", pc.output, "--disable-auto-launch"}
	return l, nil
}

// startComfy starts ComfyUI on 127.0.0.1:portImage (the loopback only) and returns once it answers.
func startComfy(home string, reg *Registry, gpu string) func() (proc, error) {
	return func() (proc, error) {
		l, err := comfyLaunchFor(home, reg, gpu)
		if err != nil {
			return nil, err
		}
		if l.prepare != nil {
			if err := l.prepare(); err != nil {
				return nil, err
			}
		}
		cmd := exec.Command(l.python, l.args...)
		cmd.Dir = l.dir
		os.MkdirAll(filepath.Dir(l.log), 0o755)
		if f, err := os.OpenFile(l.log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
			defer f.Close()
			cmd.Stdout, cmd.Stderr = f, f
		}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		p := &comfyProc{cmd: cmd, done: make(chan struct{})}
		go func() { cmd.Wait(); close(p.done) }()
		if err := waitURL("ComfyUI", comfyBase()+"/system_stats", 3*time.Minute, time.Second, p.done); err != nil {
			p.Stop()
			return nil, err
		}
		return p, nil
	}
}

func probeURL(u string) func() bool {
	return func() bool {
		c := http.Client{Timeout: 5 * time.Second}
		resp, err := c.Get(u)
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == 200
	}
}

// --- ComfyUI API

// comfyRun queues a graph on the ComfyUI at base and returns the first picture it saves (PNG bytes).
// When ctx ends first, the job is interrupted.
func comfyRun(ctx context.Context, base string, graph map[string]any, every time.Duration) ([]byte, error) {
	c := &http.Client{}
	do := func(method, path string, in any) ([]byte, error) {
		var body io.Reader
		if in != nil {
			b, _ := json.Marshal(in)
			body = bytes.NewReader(b)
		}
		req, err := http.NewRequestWithContext(ctx, method, base+path, body)
		if err != nil {
			return nil, err
		}
		if in != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("ComfyUI %s: HTTP %d: %.800s", path, resp.StatusCode, b)
		}
		return b, nil
	}
	interrupt := func() {
		req, _ := http.NewRequest("POST", base+"/interrupt", nil)
		if resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req); err == nil {
			resp.Body.Close()
		}
	}
	b, err := do("POST", "/prompt", map[string]any{"prompt": graph})
	if err != nil {
		return nil, err
	}
	var queued struct {
		PromptID string `json:"prompt_id"`
	}
	if json.Unmarshal(b, &queued) != nil || queued.PromptID == "" {
		return nil, fmt.Errorf("ComfyUI /prompt: no prompt_id in %.200s", b)
	}
	for {
		b, err := do("GET", "/history/"+queued.PromptID, nil)
		if err != nil {
			if ctx.Err() != nil {
				interrupt()
			}
			return nil, err
		}
		var hist map[string]struct {
			Status struct {
				StatusStr string          `json:"status_str"`
				Messages  json.RawMessage `json:"messages"`
			} `json:"status"`
			Outputs map[string]struct {
				Images []struct{ Filename, Subfolder, Type string } `json:"images"`
			} `json:"outputs"`
		}
		if err := json.Unmarshal(b, &hist); err != nil {
			return nil, fmt.Errorf("ComfyUI /history: bad JSON")
		}
		if e, ok := hist[queued.PromptID]; ok {
			if e.Status.StatusStr == "error" {
				msg := string(e.Status.Messages)
				if len(msg) > 800 {
					msg = msg[len(msg)-800:]
				}
				return nil, fmt.Errorf("ComfyUI failed: %s", msg)
			}
			for _, o := range e.Outputs {
				for _, im := range o.Images {
					q := url.Values{"filename": {im.Filename}, "subfolder": {im.Subfolder}, "type": {im.Type}}
					return do("GET", "/view?"+q.Encode(), nil)
				}
			}
			if e.Status.StatusStr == "success" {
				return nil, errors.New("ComfyUI finished without a picture")
			}
		}
		select {
		case <-ctx.Done():
			interrupt()
			return nil, ctx.Err()
		case <-time.After(every):
		}
	}
}

// --- POST /lai/image

// ImageRequest is the body of POST /lai/image. Zero w, h, steps mean the model's defaults; a missing seed is random.
type ImageRequest struct {
	Model  string `json:"model"`
	Prompt string `json:"prompt"`
	W      int    `json:"w"`
	H      int    `json:"h"`
	Seed   *int64 `json:"seed"`
	Steps  int    `json:"steps"`
}

// imageModels are the picture models this server can make, sorted.
func (s *Server) imageModels() []string {
	var out []string
	for _, k := range sortedKeys(s.Reg.Image) {
		if s.Reg.Image[k].imageRunnable(s.Host.GPU) {
			out = append(out, k)
		}
	}
	return out
}

// defaultImage is the model a request without one gets: klein when this server makes it, else the first it can.
func (s *Server) defaultImage() string {
	ms := s.imageModels()
	for _, k := range ms {
		if k == defaultImageModel {
			return k
		}
	}
	if len(ms) > 0 {
		return ms[0]
	}
	return defaultImageModel
}

func checkDim(name string, v int) error {
	if v < 64 || v > 2048 || v%16 != 0 {
		return fmt.Errorf("%s must be a multiple of 16 between 64 and 2048", name)
	}
	return nil
}

func (s *Server) handleImage(w http.ResponseWriter, r *http.Request) {
	var req ImageRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "bad JSON: " + err.Error()})
		return
	}
	if req.Model == "" {
		req.Model = s.defaultImage()
	}
	im, ok := s.Reg.Image[req.Model]
	if !ok || !im.imageRunnable(s.Host.GPU) {
		writeJSON(w, 404, map[string]string{"error": fmt.Sprintf("unknown image model %q (%s)", req.Model, strings.Join(s.imageModels(), ", "))})
		return
	}
	if strings.TrimSpace(req.Prompt) == "" || len(req.Prompt) > 10000 {
		writeJSON(w, 400, map[string]string{"error": "prompt must be 1 to 10000 characters"})
		return
	}
	if req.W == 0 {
		req.W = im.Defaults.W
	}
	if req.H == 0 {
		req.H = im.Defaults.H
	}
	if req.Steps == 0 {
		req.Steps = im.Defaults.Steps
	}
	for name, v := range map[string]int{"w": req.W, "h": req.H} {
		if err := checkDim(name, v); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	if req.Steps < 1 || req.Steps > 100 {
		writeJSON(w, 400, map[string]string{"error": "steps must be 1 to 100"})
		return
	}
	seed := rand.Int63n(1<<31 + 1)
	if req.Seed != nil && *req.Seed >= 0 {
		seed = *req.Seed
	}
	graph, err := workflowGraph(im.Workflow, req.Prompt, req.W, req.H, req.Steps, seed)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	select { // one image job at a time: the others queue here
	case s.imgSem <- struct{}{}:
		defer func() { <-s.imgSem }()
	case <-r.Context().Done():
		return
	}
	done, err := s.M.AcquireImage()
	if err != nil {
		writeError(w, err)
		return
	}
	defer done()
	ctx, cancel := context.WithTimeout(r.Context(), imageTimeout)
	defer cancel()
	png, err := comfyRun(ctx, s.ComfyBase, graph, imagePollEvery)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("X-Lai-Seed", fmt.Sprint(seed))
	w.Write(png)
}
