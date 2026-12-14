package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// tinyPNG starts with the PNG signature, which is all the client checks.
var tinyPNG = []byte("\x89PNG\r\n\x1a\nfake")

func init() { imagePollEvery = 2 * time.Millisecond }

// fakeComfy is a ComfyUI API: /prompt queues, /history answers once the gate (if any) is closed, /view serves the PNG.
type fakeComfy struct {
	*httptest.Server
	gate              chan struct{}
	active, maxActive atomic.Int32
	prompts           atomic.Int32
	mu                sync.Mutex
	graphs            []map[string]any
	failHistory       bool
	finished          map[string]bool
}

func newFakeComfy(t *testing.T) *fakeComfy {
	f := &fakeComfy{finished: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /prompt", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Prompt map[string]any }
		json.NewDecoder(r.Body).Decode(&body)
		n := f.active.Add(1)
		for {
			m := f.maxActive.Load()
			if n <= m || f.maxActive.CompareAndSwap(m, n) {
				break
			}
		}
		id := fmt.Sprintf("p%d", f.prompts.Add(1))
		f.mu.Lock()
		f.graphs = append(f.graphs, body.Prompt)
		f.mu.Unlock()
		fmt.Fprintf(w, `{"prompt_id":%q}`, id)
	})
	mux.HandleFunc("GET /history/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if f.gate != nil {
			select {
			case <-f.gate:
			default:
				io.WriteString(w, "{}")
				return
			}
		}
		f.mu.Lock()
		if !f.finished[id] {
			f.finished[id] = true
			f.active.Add(-1)
		}
		f.mu.Unlock()
		if f.failHistory {
			fmt.Fprintf(w, `{%q:{"status":{"status_str":"error","messages":["boom"]}}}`, id)
			return
		}
		fmt.Fprintf(w, `{%q:{"status":{"status_str":"success"},"outputs":{"save":{"images":[{"filename":"lai-klein_00001_.png","subfolder":"","type":"output"}]}}}}`, id)
	})
	mux.HandleFunc("GET /view", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("filename") != "lai-klein_00001_.png" {
			w.WriteHeader(404)
			return
		}
		w.Write(tinyPNG)
	})
	mux.HandleFunc("POST /interrupt", func(w http.ResponseWriter, r *http.Request) {})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

// slotFake records what the slot does, in order: chat and ComfyUI starts and stops and the GPU waits.
type slotFake struct {
	fakeStarter
	events  []string
	evMu    sync.Mutex
	gpuErr  error
	imgGate chan struct{}
}

func (s *slotFake) ev(e string) { s.evMu.Lock(); s.events = append(s.events, e); s.evMu.Unlock() }
func (s *slotFake) log() string {
	s.evMu.Lock()
	defer s.evMu.Unlock()
	return strings.Join(s.events, ",")
}

type evProc struct {
	proc
	s       *slotFake
	name    string
	stopped atomic.Bool
}

func (p *evProc) Stop() error {
	if p.stopped.CompareAndSwap(false, true) {
		p.s.ev("stop-" + p.name)
	}
	return p.proc.Stop()
}

func (s *slotFake) startChat(key, engine string) (proc, error) {
	s.ev("start-chat")
	p, err := s.fakeStarter.start(key, engine)
	return &evProc{proc: p, s: s, name: "chat"}, err
}

func (s *slotFake) startImage() (proc, error) {
	s.ev("start-image")
	if s.imgGate != nil {
		<-s.imgGate
	}
	return &evProc{proc: &fakeProc{done: make(chan struct{})}, s: s, name: "image"}, nil
}

func (s *slotFake) wait() error { s.ev("gpu-wait"); return s.gpuErr }

func newSlot(t *testing.T) (*Manager, *fakeClock, *slotFake) {
	s := &slotFake{}
	clk := &fakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	m := newManager(clk, s.startChat, "strata", 20*time.Minute)
	m.startImg, m.gpuFree = s.startImage, s.wait
	return m, clk, s
}

func TestChatToImageHandoffAndBack(t *testing.T) {
	m, _, s := newSlot(t)
	if err := m.Load("qwen4", ""); err != nil {
		t.Fatal(err)
	}
	rel, err := m.AcquireImage()
	if err != nil {
		t.Fatal(err)
	}
	if st := m.Status(); st.State != stReady || st.Kind != kindImage || st.InFlight != 1 {
		t.Errorf("image status %+v", st)
	}
	rel()
	// chat first stops, the GPU is waited for, then ComfyUI starts
	if got := s.log(); got != "start-chat,stop-chat,gpu-wait,start-image" {
		t.Errorf("chat -> image: %s", got)
	}
	// a second job reuses the running ComfyUI
	rel, _ = m.AcquireImage()
	rel()
	if strings.Count(s.log(), "start-image") != 1 {
		t.Errorf("ComfyUI restarted: %s", s.log())
	}
	// the next chat request stops the idle ComfyUI and loads chat
	rel, err = m.Acquire("qwen4")
	if err != nil {
		t.Fatal(err)
	}
	rel()
	if got := s.log(); !strings.HasSuffix(got, "stop-image,gpu-wait,start-chat") {
		t.Errorf("image -> chat: %s", got)
	}
	if st := m.Status(); st.Kind != kindChat || st.Model != "qwen4" {
		t.Errorf("status %+v", st)
	}
	if s.maxAlive.Load() > 1 {
		t.Error("two chat engines at once")
	}
}

func TestChatToChatSwapDoesNotWaitForGPU(t *testing.T) {
	m, _, s := newSlot(t)
	m.Load("qwen4", "")
	m.Load("cyber", "llamacpp")
	if strings.Contains(s.log(), "gpu-wait") {
		t.Errorf("chat swap changed: %s", s.log())
	}
}

func TestBusyBothWays(t *testing.T) {
	m, _, _ := newSlot(t)
	m.Load("qwen4", "")
	chatReq, _ := m.Acquire("qwen4")
	if _, err := m.AcquireImage(); err == nil || err.Error() != "busy with qwen4" {
		t.Fatalf("image while chat runs: %v", err)
	}
	if m.Status().Kind != kindChat {
		t.Error("blocked image changed the slot")
	}
	chatReq()
	img, err := m.AcquireImage()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Acquire("qwen4"); err == nil || err.Error() != "busy with image" {
		t.Fatalf("chat while image runs: %v", err)
	}
	if err := m.Load("qwen4", ""); err == nil {
		t.Fatal("explicit load must be blocked too")
	}
	if m.Status().Kind != kindImage {
		t.Error("blocked chat changed the slot")
	}
	img()
	if _, err := m.Acquire(""); err != errNoModel { // idle ComfyUI is no chat model
		t.Errorf("no model with ComfyUI up: %v", err)
	}
	rel, err := m.Acquire("qwen4")
	if err != nil {
		t.Fatal(err)
	}
	rel()
}

func TestImageIdleStopAndAwake(t *testing.T) {
	m, clk, s := newSlot(t)
	var awake, released atomic.Int32
	m.awake = func() func() { awake.Add(1); return func() { released.Add(1) } }
	rel, _ := m.AcquireImage()
	if awake.Load() != 1 {
		t.Error("keep-awake not held while ComfyUI runs")
	}
	clk.Add(60 * time.Minute) // a job running that long is activity
	m.Tick()
	if m.Status().State != stReady {
		t.Fatal("stopped with a job open")
	}
	rel()
	clk.Add(19 * time.Minute)
	m.Tick()
	if m.Status().State != stReady {
		t.Fatal("stopped too early")
	}
	clk.Add(2 * time.Minute)
	m.Tick()
	if st := m.Status(); st.State != stIdle || st.Kind != "" || !strings.HasSuffix(s.log(), "stop-image") || released.Load() != 1 {
		t.Errorf("idle stop: %+v %s released %d", st, s.log(), released.Load())
	}
}

func TestImageProbeAndGPUTimeout(t *testing.T) {
	m, _, s := newSlot(t)
	var healthy atomic.Bool
	healthy.Store(true)
	m.probeImg = healthy.Load
	m.probe = func() bool { t.Error("chat probe used for ComfyUI"); return true }
	rel, _ := m.AcquireImage()
	rel()
	healthy.Store(false)
	m.Tick()
	if st := m.Status(); st.State != stIdle || st.Error == "" {
		t.Errorf("dead ComfyUI: %+v", st)
	}
	// the GPU never frees: the image job fails, nothing runs, chat was stopped
	m2, _, s2 := newSlot(t)
	m2.Load("qwen4", "")
	s2.gpuErr = fmt.Errorf("GPU still holds 7000 MiB")
	if _, err := m2.AcquireImage(); err == nil || !strings.Contains(err.Error(), "7000 MiB") {
		t.Fatalf("got %v", err)
	}
	if st := m2.Status(); st.State != stIdle || strings.Contains(s2.log(), "start-image") {
		t.Errorf("%+v %s", st, s2.log())
	}
	_ = s
}

func TestImageNotSetUp(t *testing.T) {
	m, _, _ := newSlot(t)
	m.startImg = nil
	if _, err := m.AcquireImage(); err != errNoImage {
		t.Errorf("got %v", err)
	}
}

func TestWaitGPUFree(t *testing.T) {
	used := []int{7000, 3000, 100}
	i := 0
	err := waitGPUFree(func() (int, error) { v := used[i]; i++; return v, nil }, 500, time.Second, time.Millisecond)
	if err != nil || i != 3 {
		t.Errorf("err %v after %d reads", err, i)
	}
	if err := waitGPUFree(func() (int, error) { return 7000, nil }, 500, 10*time.Millisecond, time.Millisecond); err == nil || !strings.Contains(err.Error(), "7000 MiB") {
		t.Errorf("timeout: %v", err)
	}
	if err := waitGPUFree(func() (int, error) { return 0, fmt.Errorf("no nvidia-smi") }, 500, time.Second, time.Millisecond); err == nil {
		t.Error("read error must fail")
	}
}

func newImageServer(t *testing.T) (*httptest.Server, *fakeComfy, *Manager, *slotFake) {
	return newImageServerOn(t, testRegistry(t))
}

func newImageServerOn(t *testing.T, reg *Registry) (*httptest.Server, *fakeComfy, *Manager, *slotFake) {
	t.Helper()
	m, _, s := newSlot(t)
	fc := newFakeComfy(t)
	eng := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "{}") }))
	t.Cleanup(eng.Close)
	target, _ := url.Parse(eng.URL)
	srv := newServer(m, reg, Host{Engine: "strata", GPU: "cuda", IdleMinutes: 20}, target)
	srv.ComfyBase = fc.URL
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	return hs, fc, m, s
}

func postImage(t *testing.T, base, body string) (int, []byte, http.Header) {
	t.Helper()
	resp, err := http.Post(base+"/lai/image", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b, resp.Header
}

func TestImageEndpointMakesPNGAndHandsOffFromChat(t *testing.T) {
	hs, fc, m, s := newImageServer(t)
	m.Load("qwen4", "")
	code, b, h := postImage(t, hs.URL, `{"prompt":"a red fox","seed":42,"w":512,"h":768}`)
	if code != 200 || string(b) != string(tinyPNG) || h.Get("Content-Type") != "image/png" || h.Get("X-Lai-Seed") != "42" {
		t.Fatalf("%d %q %v", code, b, h)
	}
	if got := s.log(); got != "start-chat,stop-chat,gpu-wait,start-image" {
		t.Errorf("hand-off: %s", got)
	}
	// klein is the default model; the graph got the request's size, seed and prompt
	g := fc.graphs[0]
	if g["unet"].(map[string]any)["inputs"].(map[string]any)["unet_name"] != "flux-2-klein-4b-Q8_0.gguf" {
		t.Error("default model is not klein")
	}
	if in := g["lat"].(map[string]any)["inputs"].(map[string]any); in["width"] != float64(512) || in["height"] != float64(768) {
		t.Errorf("size %v", in)
	}
	if g["pos"].(map[string]any)["inputs"].(map[string]any)["text"] != "a red fox" || g["noise"].(map[string]any)["inputs"].(map[string]any)["noise_seed"] != float64(42) {
		t.Error("prompt/seed not in the graph")
	}
	code, _, _ = postImage(t, hs.URL, `{"model":"zimage","prompt":"x"}`)
	if code != 200 || fc.graphs[1]["ks"] == nil {
		t.Errorf("zimage: %d", code)
	}
	if code, _, h := postImage(t, hs.URL, `{"prompt":"x"}`); code != 200 || h.Get("X-Lai-Seed") == "" {
		t.Errorf("random seed: %d %v", code, h)
	}
	// the next chat request reloads chat
	if rel, err := m.Acquire("qwen4"); err != nil {
		t.Fatal(err)
	} else {
		rel()
	}
	if st := m.Status(); st.Kind != kindChat {
		t.Errorf("%+v", st)
	}
}

func TestImageEndpointInputsAndErrors(t *testing.T) {
	hs, fc, m, _ := newImageServer(t)
	for body, want := range map[string]int{
		`{"prompt":""}`:                       400,
		`{"prompt":"x","w":1000}`:             400,
		`{"prompt":"x","h":4096}`:             400,
		`{"prompt":"x","steps":500}`:          400,
		`not json`:                            400,
		`{"model":"qwen-image","prompt":"x"}`: 404, // the Mac's model is not the server's
		`{"model":"nope","prompt":"x"}`:       404,
	} {
		if code, _, _ := postImage(t, hs.URL, body); code != want {
			t.Errorf("%s: %d, want %d", body, code, want)
		}
	}
	if fc.prompts.Load() != 0 {
		t.Error("a refused request reached ComfyUI")
	}
	// chat request in flight: 409
	m.Load("qwen4", "")
	done, _ := m.Acquire("qwen4")
	code, b, _ := postImage(t, hs.URL, `{"prompt":"x"}`)
	if code != 409 || !strings.Contains(string(b), "busy with qwen4") {
		t.Errorf("busy: %d %s", code, b)
	}
	done()
	// a ComfyUI failure is a 500 with its message, and ComfyUI stays up for the next job
	fc.failHistory = true
	if code, b, _ := postImage(t, hs.URL, `{"prompt":"x"}`); code != 500 || !strings.Contains(string(b), "boom") {
		t.Errorf("failed job: %d %s", code, b)
	}
	if m.Status().InFlight != 0 {
		t.Error("failed job still counted in flight")
	}
	// pictures not set up: 503
	m.startImg = nil
	m.Unload()
	if code, _, _ := postImage(t, hs.URL, `{"prompt":"x"}`); code != 503 {
		t.Errorf("not set up: %d", code)
	}
}

func TestImageJobsRunOneAtATimeAndChatGets409(t *testing.T) {
	hs, fc, m, _ := newImageServer(t)
	fc.gate = make(chan struct{})
	var wg sync.WaitGroup
	codes := make(chan int, 3)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); c, _, _ := postImage(t, hs.URL, `{"prompt":"x"}`); codes <- c }()
	}
	for fc.prompts.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(30 * time.Millisecond) // the others must be queued, not running
	if n := fc.prompts.Load(); n != 1 {
		t.Errorf("%d prompts queued while the first runs", n)
	}
	// acceptance 4: chat during a running job
	resp, err := http.Post(hs.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"qwen4"}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 409 || !strings.Contains(string(b), "busy with image") {
		t.Errorf("chat during image: %d %s", resp.StatusCode, b)
	}
	close(fc.gate)
	wg.Wait()
	close(codes)
	for c := range codes {
		if c != 200 {
			t.Errorf("job answered %d", c)
		}
	}
	if fc.maxActive.Load() != 1 || fc.prompts.Load() != 3 {
		t.Errorf("max %d at once, %d prompts", fc.maxActive.Load(), fc.prompts.Load())
	}
	// after the jobs, chat works
	resp, err = http.Post(hs.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"qwen4"}`))
	if err != nil || resp.StatusCode != 200 {
		t.Errorf("chat after image: %v %v", err, resp)
	}
	if m.Status().Kind != kindChat {
		t.Errorf("%+v", m.Status())
	}
}

func TestStatusShowsKind(t *testing.T) {
	hs, _, m, _ := newImageServer(t)
	rel, _ := m.AcquireImage()
	var st Status
	if err := call(&http.Client{}, "GET", hs.URL+"/lai/status", nil, &st); err != nil || st.Kind != kindImage {
		t.Fatalf("%v %+v", err, st)
	}
	rel()
	var b strings.Builder
	printStatus(&b, HostEntry{"x", "http://x"}, st)
	if !strings.Contains(b.String(), "image (ComfyUI)") {
		t.Errorf("printStatus: %s", b.String())
	}
}

func TestComfyRunErrors(t *testing.T) {
	fc := newFakeComfy(t)
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		io.WriteString(w, `{"error":"node_errors"}`)
	}))
	defer bad.Close()
	if _, err := comfyRun(t.Context(), bad.URL, map[string]any{}, time.Millisecond); err == nil || !strings.Contains(err.Error(), "node_errors") {
		t.Errorf("rejected prompt: %v", err)
	}
	fc.gate = make(chan struct{}) // never finishes: the context ends it
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if _, err := comfyRun(ctx, fc.URL, map[string]any{}, time.Millisecond); err == nil {
		t.Error("timeout must end the job")
	}
}

// --- registry and workflows

func TestImageRegistryEntries(t *testing.T) {
	home := t.TempDir()
	r, err := LoadRegistry(home)
	if err != nil {
		t.Fatal(err)
	}
	enc := map[string]string{}
	for key, wf := range map[string]string{"klein": "klein", "zimage": "zimage"} {
		im := r.Image[key]
		if im.Workflow != wf || !im.imageRunnable("cuda") || im.Defaults.W != 1024 || im.Defaults.H != 1024 {
			t.Errorf("%s: %+v", key, im)
		}
		it := mustItem(t, r, key)
		if len(it.Files) != 3 {
			t.Errorf("%s: %d files", key, len(it.Files))
		}
		for _, lf := range it.Files {
			if !strings.HasPrefix(lf.Path, filepath.Join(home, "models", "image")+string(filepath.Separator)) {
				t.Errorf("%s: %s not under ~/models/image", key, lf.Path)
			}
			if m := hfResolve.FindStringSubmatch(lf.File.URL); m == nil || !hfCommit.MatchString(m[1]) || len(lf.File.SHA256) != 64 {
				t.Errorf("%s: unpinned or unchecked %s", key, lf.File.URL)
			}
			if strings.HasSuffix(lf.Path, "qwen_3_4b.safetensors") {
				enc[key] = lf.Path + " " + lf.File.SHA256
			}
		}
	}
	if enc["klein"] == "" || enc["klein"] != enc["zimage"] {
		t.Errorf("the text encoder must be one file in both: %q %q", enc["klein"], enc["zimage"])
	}
	if r.Image["klein"].Defaults.Steps != 4 || r.Image["zimage"].Defaults.Steps != 8 {
		t.Error("measured step counts")
	}
	// the Mac server's model: its own ComfyUI home, the qwen-image workflow, not runnable on a CUDA server
	q := r.Image["qwen-image"]
	if q.Workflow != "qwen-image" || !q.imageRunnable("metal") || q.imageRunnable("cuda") || q.Models != "" || q.Home != filepath.Join(home, "ComfyUI") || q.Defaults.W != 768 {
		t.Errorf("qwen-image changed: %+v", q)
	}
	// the workflows name files the registry provides
	for key, g := range map[string]map[string]any{"klein": kleinGraph("p", 1024, 1024, 4, 1), "zimage": zimageGraph("p", 1024, 1024, 8, 1)} {
		for _, n := range []string{"unet", "clip", "vae"} {
			in := g[n].(node)["inputs"].(node)
			var name string
			for _, k := range []string{"unet_name", "clip_name", "vae_name"} {
				if v, ok := in[k].(string); ok {
					name = v
				}
			}
			found := false
			for _, lf := range mustItem(t, r, key).Files {
				found = found || filepath.Base(lf.Path) == name
			}
			if !found {
				t.Errorf("%s: workflow wants %s, registry has no such file", key, name)
			}
		}
	}
}

func TestPCImageModelsDoNotFollowABranch(t *testing.T) {
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, ".config", "lai"), 0o755)
	bad := "[image.klein]\nworkflow = \"klein\"\nmodels = \"~/m\"\nfiles = [{ url = \"https://huggingface.co/a/b/resolve/main/x.gguf\", sha256 = \"" + strings.Repeat("0", 64) + "\" }]\n"
	os.WriteFile(filepath.Join(home, ".config", "lai", "models.toml"), []byte(bad), 0o644)
	if _, err := LoadRegistry(home); err == nil || !strings.Contains(err.Error(), "pin a commit") {
		t.Errorf("got %v", err)
	}
}

func TestPCGraphsMatchTheBench(t *testing.T) {
	for name, got := range map[string]map[string]any{
		"klein":  kleinGraph("a lighthouse at dusk", 768, 512, 4, 11),
		"zimage": zimageGraph("a lighthouse at dusk", 768, 512, 8, 11),
	} {
		b, err := os.ReadFile("testdata/graph-" + name + ".json") // image-bench.py's graph, same prompt, seed 11, 768x512
		if err != nil {
			t.Fatal(err)
		}
		var want, have any
		json.Unmarshal(b, &want)
		gb, _ := json.Marshal(got)
		json.Unmarshal(gb, &have)
		if !reflect.DeepEqual(have, want) {
			t.Errorf("%s differs from the bench:\n got %s\nwant %s", name, gb, b)
		}
	}
	if _, err := workflowGraph("nope", "p", 1, 1, 1, 1); err == nil {
		t.Error("unknown workflow must fail")
	}
}

// --- client

// imageHost is a lai server with a fake ComfyUI behind it, as a client sees it: a home with a hosts.toml naming it.
func imageHost(t *testing.T) (home string, reg *Registry, fc *fakeComfy) {
	t.Helper()
	home = t.TempDir()
	reg = testRegistryWithImages(t, home)
	hs, fc, _, _ := newImageServerOn(t, reg)
	setHosts(t, home, "default = \"gpu-box\"\n[hosts.gpu-box]\nurl = \""+hs.URL+"\"\n")
	return home, reg, fc
}

func setHosts(t *testing.T, home, content string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(hostsPath(home)), 0o755)
	if err := os.WriteFile(hostsPath(home), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestImgSavesPNG(t *testing.T) {
	home, reg, _ := imageHost(t)
	var opened []string
	old := openFile
	openFile = func(p string) { opened = append(opened, p) }
	defer func() { openFile = old }()
	if err := runImg(reg, home, []string{"a red fox", "--seed", "7"}); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(home, "Pictures", "lai", "*-7.png"))
	if len(files) != 1 {
		t.Fatalf("saved %v", files)
	}
	if b, _ := os.ReadFile(files[0]); string(b) != string(tinyPNG) {
		t.Error("PNG bytes differ")
	}
	if len(opened) != 1 || opened[0] != files[0] {
		t.Errorf("opened %v", opened)
	}
	opened = nil
	if err := runImg(reg, home, []string{"--no-open", "--model", "zimage", "--w", "512", "--h", "512", "a fox"}); err != nil || len(opened) != 0 {
		t.Errorf("--no-open: %v %v", err, opened)
	}
	if err := runImg(reg, home, []string{"x", "--model", "nope"}); err == nil || !strings.Contains(err.Error(), "unknown image model") {
		t.Errorf("unknown model: %v", err)
	}
	if err := runImg(reg, home, nil); err == nil {
		t.Error("no prompt must fail")
	}
	if err := runImg(reg, home, []string{"x", "--w", "1000", "--no-open"}); err == nil || !strings.Contains(err.Error(), "multiple of 16") {
		t.Errorf("server error text: %v", err)
	}
	// qwen-image is a Mac server's model: a CUDA server cannot run it, so no host does
	if err := runImg(reg, home, []string{"x", "--model", "qwen-image", "--no-open"}); err == nil || !strings.Contains(err.Error(), "no host can run qwen-image") {
		t.Errorf("qwen-image on a cuda server: %v", err)
	}
}

// testRegistryWithImages loads the embedded registry under home and creates the picture models' files, so a
// server built over it reports them as downloaded.
func testRegistryWithImages(t *testing.T, home string) *Registry {
	t.Helper()
	reg, err := LoadRegistry(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"klein", "zimage"} {
		for _, lf := range mustItem(t, reg, k).Files {
			os.MkdirAll(filepath.Dir(lf.Path), 0o755)
			os.WriteFile(lf.Path, []byte("x"), 0o644)
		}
	}
	return reg
}

func TestRemoteBenchImage(t *testing.T) {
	home, reg, fc := imageHost(t)
	if err := runBench(reg, home, []string{"klein"}); err != nil {
		t.Fatal(err)
	}
	if fc.prompts.Load() != 3 {
		t.Errorf("%d runs", fc.prompts.Load())
	}
	if err := runBench(reg, home, []string{"qwen-image"}); err == nil || !strings.Contains(err.Error(), "no host can run qwen-image") {
		t.Errorf("qwen-image: %v", err)
	}
}

// --- PC install

func TestComfyPCPathsAndInstallDetection(t *testing.T) {
	home := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	}
	p := comfyPaths(home)
	y := p.modelPathsYAML()
	for _, want := range []string{"base_path: " + filepath.ToSlash(filepath.Join(home, "models", "image")), "diffusion_models: diffusion_models", "text_encoders: text_encoders", "vae: vae"} {
		if !strings.Contains(y, want) {
			t.Errorf("yaml lacks %q:\n%s", want, y)
		}
	}
	if strings.Contains(y, `\`) {
		t.Error("backslashes in the yaml")
	}
	if err := p.writeModelPaths(); err != nil || !fileHas(p.yaml, y) {
		t.Fatalf("write: %v", err)
	}
	steps := imageSteps(home)
	done := func() (n int) {
		for _, s := range steps {
			if s.done() {
				n++
			}
		}
		return
	}
	if done() != 1 { // only the yaml is there
		t.Errorf("%d steps done on an empty machine", done())
	}
	// a by-hand install with the same layout counts as installed
	site := filepath.Join(p.venv, "Lib", "site-packages")
	if runtime.GOOS != "windows" {
		site = filepath.Join(p.venv, "lib", "python3.12", "site-packages")
	}
	for _, d := range []string{filepath.Dir(p.uv), filepath.Dir(p.python), p.comfy, p.gguf,
		filepath.Join(site, "torch"), filepath.Join(site, "aiohttp"), filepath.Join(site, "gguf")} {
		os.MkdirAll(d, 0o755)
	}
	for _, f := range []string{p.uv, p.python, filepath.Join(p.comfy, "main.py"), filepath.Join(p.gguf, "__init__.py")} {
		os.WriteFile(f, nil, 0o755)
	}
	if done() != len(steps) {
		t.Errorf("hand-made install not accepted: %d of %d steps done", done(), len(steps))
	}
	if !strings.Contains(p.root, "lai") || filepath.Base(filepath.Dir(p.comfy)) != "comfyui" {
		t.Errorf("layout %s %s", p.root, p.comfy)
	}
}

func TestInstallTopDirAndPinnedDownloads(t *testing.T) {
	z := makeZip(t, map[string]string{"ComfyUI-0.48.0/main.py": "x", "ComfyUI-0.48.0/nodes/a.py": "y"})
	dest := filepath.Join(t.TempDir(), "comfyui", "ComfyUI")
	os.MkdirAll(dest, 0o755)
	os.WriteFile(filepath.Join(dest, "stale"), nil, 0o644)
	if err := installTopDir(z, dest); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(dest, "main.py")) || !exists(filepath.Join(dest, "nodes", "a.py")) || exists(filepath.Join(dest, "stale")) {
		t.Error("top directory not flattened into dest")
	}
	if exists(dest + ".unpack") {
		t.Error("temp dir left behind")
	}
	two := makeZip(t, map[string]string{"a/x": "1", "b/y": "2"})
	if err := installTopDir(two, filepath.Join(t.TempDir(), "d")); err == nil {
		t.Error("two top directories must be refused")
	}
	for _, s := range []string{uvSHA, comfyZipSHA, ggufSHA} {
		if len(s) != 64 {
			t.Errorf("bad pinned sha %q", s)
		}
	}
	if !strings.Contains(uvURL, "/"+uvVersion+"/") || !strings.Contains(comfyZipURL, comfyTag) || !strings.Contains(ggufURL, ggufCommit) {
		t.Error("download URLs do not match the pinned versions")
	}
}

func TestSetupImageIsNotForAMac(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip()
	}
	if err := runSetup(testRegistry(t), t.TempDir(), []string{"--server", "--image", "--dry-run"}); err == nil || !strings.Contains(err.Error(), "Mac") {
		t.Errorf("got %v", err)
	}
}

// A client is set up for OpenCode only: no engines, no ComfyUI, no models to pull; server flags need --server.
func TestSetupWithoutServerIsClientOnly(t *testing.T) {
	home := t.TempDir()
	if err := runSetup(testRegistry(t), home, []string{"--autostart"}); err == nil || !strings.Contains(err.Error(), "add --server") {
		t.Errorf("--autostart without --server: %v", err)
	}
	if err := runSetup(testRegistry(t), home, []string{"--dry-run"}); err != nil {
		t.Fatal(err)
	}
	if exists(hostPath(home)) || exists(filepath.Join(home, "ComfyUI")) {
		t.Error("client setup wrote server files")
	}
}
