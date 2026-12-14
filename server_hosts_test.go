package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// --- POST /lai/pull

// pullServer is a lai server whose registry has one tiny chat model "tiny" served by a fake download host.
func pullServer(t *testing.T, data []byte, gate chan struct{}) (srv *httptest.Server, dir string, hits *int) {
	t.Helper()
	n := 0
	dl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		if gate != nil {
			<-gate
		}
		http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader(data))
	}))
	t.Cleanup(dl.Close)
	sum := sha256.Sum256(data)
	dir = t.TempDir()
	reg := &Registry{Chat: map[string]Chat{"tiny": {Name: "Tiny", Dir: dir, Files: []File{{URL: dl.URL + "/tiny.gguf", SHA256: hex.EncodeToString(sum[:])}},
		Engines: map[string]EngineCfg{"strata": {}}}}}
	srv, _ = startServer(t, reg, strataBox)
	return srv, dir, &n
}

func readPull(t *testing.T, resp *http.Response) []PullEvent {
	t.Helper()
	defer resp.Body.Close()
	var evs []PullEvent
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		var ev PullEvent
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatalf("bad line %q", sc.Text())
		}
		evs = append(evs, ev)
	}
	return evs
}

func TestPullStreamsProgressOnTheServersDisk(t *testing.T) {
	old := progressEvery
	progressEvery = 0
	defer func() { progressEvery = old }()
	data := []byte(strings.Repeat("0123456789", 300000)) // several reads
	srv, dir, _ := pullServer(t, data, nil)

	resp, err := http.Post(srv.URL+"/lai/pull", "application/json", strings.NewReader(`{"model":"tiny"}`))
	if err != nil || resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("%v %v", err, resp)
	}
	evs := readPull(t, resp)
	var progress int
	for _, ev := range evs {
		if ev.Status == pullProgress {
			progress++
			if ev.File != "tiny.gguf" || ev.Total != int64(len(data)) || ev.Done <= 0 {
				t.Errorf("progress %+v", ev)
			}
		}
	}
	last := evs[len(evs)-1]
	if progress == 0 || last.Status != pullDone || last.Error != "" || evs[len(evs)-2].Status != pullDownloaded {
		t.Errorf("events %+v", evs)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "tiny.gguf")); !bytes.Equal(b, data) {
		t.Error("the file is not on the server's disk")
	}
	// again: only verified
	resp, _ = http.Post(srv.URL+"/lai/pull", "application/json", strings.NewReader(`{"model":"tiny"}`))
	if evs := readPull(t, resp); len(evs) != 3 || evs[0].Status != pullVerifying || evs[1].Status != pullOK || evs[2].Status != pullDone {
		t.Errorf("second pull %+v", evs)
	}
}

func TestPullErrorsAndOneAtATime(t *testing.T) {
	gate := make(chan struct{})
	srv, _, _ := pullServer(t, []byte("abc"), gate)
	post := func(body string) *http.Response {
		resp, err := http.Post(srv.URL+"/lai/pull", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	for body, want := range map[string]int{`{"model":"nope"}`: 404, `{"model":""}`: 404, `not json`: 400} {
		r := post(body)
		r.Body.Close()
		if r.StatusCode != want {
			t.Errorf("%s: %d, want %d", body, r.StatusCode, want)
		}
	}
	// a second pull while one runs is refused
	first := make(chan []PullEvent)
	go func() { first <- readPull(t, post(`{"model":"tiny"}`)) }()
	var r *http.Response
	for i := 0; i < 200; i++ {
		time.Sleep(10 * time.Millisecond)
		if r = post(`{"model":"tiny"}`); r.StatusCode == 409 {
			break
		}
		r.Body.Close()
	}
	if r.StatusCode != 409 {
		t.Fatalf("second pull: %d", r.StatusCode)
	}
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if !strings.Contains(string(b), "another pull is running") {
		t.Errorf("%s", b)
	}
	close(gate)
	if evs := <-first; evs[len(evs)-1].Status != pullDone {
		t.Errorf("%+v", evs)
	}
}

// The model's sha256 is checked on the server; a bad download ends the stream with an error line, not a status code.
func TestPullBadChecksumIsAnErrorLine(t *testing.T) {
	srv, dir, _ := pullServer(t, []byte("abc"), nil)
	srv2, _ := startServer(t, &Registry{Chat: map[string]Chat{"tiny": {Dir: dir, Files: []File{{URL: srv.URL + "/lai/status", SHA256: strings.Repeat("0", 64), Dest: "x.gguf"}},
		Engines: map[string]EngineCfg{"strata": {}}}}}, strataBox)
	resp, _ := http.Post(srv2.URL+"/lai/pull", "application/json", strings.NewReader(`{"model":"tiny"}`))
	evs := readPull(t, resp)
	if last := evs[len(evs)-1]; !strings.Contains(last.Error, "sha256 mismatch") {
		t.Errorf("%+v", evs)
	}
	if exists(filepath.Join(dir, "x.gguf")) || exists(filepath.Join(dir, "x.gguf.part")) {
		t.Error("a bad file must not stay")
	}
}

func TestRunPullPrintsTheStream(t *testing.T) {
	srv, _, _ := pullServer(t, []byte("abc"), nil)
	home := t.TempDir()
	setHosts(t, home, hostsToml("gpu-box", [2]string{"gpu-box", srv.URL}))
	t.Setenv(hostEnv, "")
	reg := testRegistry(t)
	// the client's registry does not know "tiny": it refuses before any request
	if err := runPull(reg, home, []string{"tiny"}); err == nil || !strings.Contains(err.Error(), "unknown chat model") {
		t.Errorf("%v", err)
	}
	if err := runPull(reg, home, nil); err == nil {
		t.Error("usage")
	}
	// the server refuses a model its engine cannot run: one line from that host
	setHosts(t, home, hostsToml("gpu-box", [2]string{"gpu-box", modelServer(t, strataBox).URL}))
	err := runPull(reg, home, []string{"qwen-image"})
	if err == nil || !strings.HasPrefix(err.Error(), "gpu-box: ") || !strings.Contains(err.Error(), "does not run on this server") {
		t.Errorf("%v", err)
	}
	// printPull formats the lines and turns the stream's error into the result
	var out, info bytes.Buffer
	stream := `{"file":"a.gguf","status":"verifying"}
{"file":"a.gguf","status":"ok"}
{"file":"b.gguf","status":"linked","note":"/m/a/b.gguf"}
{"file":"c.gguf","status":"progress","done":1500000000,"total":3000000000}
{"file":"c.gguf","status":"downloaded"}
{"status":"done"}
`
	if err := printPull(strings.NewReader(stream), &out, &info); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "a.gguf: verifying\na.gguf: ok\nb.gguf: linked from /m/a/b.gguf, sha256 ok\n") ||
		!strings.Contains(out.String(), "c.gguf: downloaded, sha256 ok") || !strings.Contains(info.String(), "c.gguf: 1.5 / 3.0 GB") {
		t.Errorf("out %q info %q", out.String(), info.String())
	}
	if err := printPull(strings.NewReader(`{"file":"a","status":"ok"}`+"\n"+`{"error":"disk full"}`+"\n"), &out, &info); err == nil || err.Error() != "disk full" {
		t.Errorf("%v", err)
	}
	if err := printPull(strings.NewReader(`{"file":"a","status":"ok"}`+"\n"), &out, &info); err == nil || !strings.Contains(err.Error(), "resume") {
		t.Errorf("a stream that ends early: %v", err)
	}
}

func TestPullFilesPerEngine(t *testing.T) {
	reg, home := registryWithFiles(t)
	paths := func(name, engine, gpu string) []string {
		lfs, err := reg.pullFiles(name, engine, gpu)
		if err != nil {
			t.Fatalf("%s on %s: %v", name, engine, err)
		}
		var out []string
		for _, lf := range lfs {
			out = append(out, strings.TrimPrefix(lf.Path, home+string(filepath.Separator)))
		}
		return out
	}
	// the files the server's engine needs: no MTP drafter for Strata, one for llama.cpp
	if got := paths("cyber", "strata", "cuda"); len(got) != 2 {
		t.Errorf("cyber on strata: %v", got)
	}
	if got := paths("cyber", "llamacpp", "metal"); len(got) != 3 || !strings.Contains(got[2], "mtp-") {
		t.Errorf("cyber on llamacpp: %v", got)
	}
	// uncensored pulls the build that engine runs
	if got := paths("uncensored", "strata", "cuda"); !strings.Contains(got[0], "qwen4-uncensored-gsq") {
		t.Errorf("uncensored on strata: %v", got)
	}
	if got := paths("uncensored", "llamacpp", "metal"); strings.Contains(got[0], "gsq") {
		t.Errorf("uncensored on llamacpp: %v", got)
	}
	if got := paths("klein", "strata", "cuda"); len(got) != 3 {
		t.Errorf("klein: %v", got)
	}
	if _, err := reg.pullFiles("klein", "llamacpp", "metal"); err == nil {
		t.Error("klein does not run on a Mac server")
	}
	if got := paths("qwen-image", "llamacpp", "metal"); len(got) != 4 || !strings.HasPrefix(got[0], "ComfyUI/models/diffusion_models/") {
		t.Errorf("qwen-image: %v", got)
	}
}

// --- a Mac server: the same binary, llama.cpp with Metal and the Home-layout ComfyUI

var macBox = Host{Engine: "llamacpp", GPU: "metal", IdleMinutes: 20}

const mtpDrafter = "models/qwen4-uncensored/mtp-Qwen4-35B-A3B-Uncensored-Q4_K_M.gguf"

// A Mac server refuses to load while the GPU wired limit is too low: HTTP 409 with the message the Mac always gave.
func TestMacServerWiredLimitRefusal(t *testing.T) {
	reg, home := registryWithFiles(t, cyberShard1, cyberShard2, mtpDrafter)
	low := fakeEnv(8000, nil)
	m := newManager(realClock{}, startReal(reg, macBox, home, low), macBox.Engine, time.Hour)
	eng := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer eng.Close()
	target, _ := url.Parse(eng.URL)
	srv := httptest.NewServer(newServer(m, reg, macBox, target).Handler())
	defer srv.Close()
	const msg = "GPU memory limit too low (8000 MB); run: sudo sysctl iogpu.wired_limit_mb=19456"
	for _, c := range []struct{ path, body string }{
		{"/lai/load", `{"model":"cyber"}`},
		{"/v1/chat/completions", `{"model":"cyber"}`}, // auto-load from OpenCode
	} {
		resp, err := http.Post(srv.URL+c.path, "application/json", strings.NewReader(c.body))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusConflict || !strings.Contains(string(b), msg) {
			t.Errorf("%s: %d %s", c.path, resp.StatusCode, b)
		}
	}
	if st := m.Status(); st.State != stIdle || !strings.Contains(st.Error, "GPU memory limit too low") {
		t.Errorf("nothing started, the refusal is the last error: %+v", st)
	}
	// a model this server cannot run is refused before any start
	resp, _ := http.Post(srv.URL+"/lai/load", "application/json", strings.NewReader(`{"model":"qwen4"}`))
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 400 || !strings.Contains(string(b), "needs a cuda GPU") {
		t.Errorf("qwen4 on a Mac server: %d %s", resp.StatusCode, b)
	}
}

// Without the Mac's guard (a Windows/Linux server, WiredMB nil) the same load is not refused for the limit.
func TestNoWiredGuardOffTheMac(t *testing.T) {
	reg, home := registryWithFiles(t, cyberShard1, cyberShard2)
	env := Env{PortOwner: func(int) string { return "llama-server (pid 7)" }}
	_, err := startReal(reg, Host{Engine: "strata", GPU: "cuda", IdleMinutes: 20}, home, env)("cyber", "strata")
	if err == nil || strings.Contains(err.Error(), "wired") || !strings.Contains(err.Error(), "port 15241 busy") {
		t.Errorf("%v", err)
	}
	var ref refusal
	if !errorsAs(err, &ref) {
		t.Errorf("a busy port is a 409 too: %T", err)
	}
}

func TestMacServerMakesQwenImagePictures(t *testing.T) {
	reg := testRegistry(t)
	m, _, s := newSlot(t)
	fc := newFakeComfy(t)
	eng := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer eng.Close()
	target, _ := url.Parse(eng.URL)
	srv := newServer(m, reg, macBox, target)
	srv.ComfyBase = fc.URL
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	code, b, _ := postImage(t, hs.URL, `{"prompt":"a lighthouse at dusk","seed":11,"w":768,"h":512}`) // no model: the server's default
	if code != 200 || string(b) != string(tinyPNG) {
		t.Fatalf("%d %s", code, b)
	}
	if !strings.Contains(s.log(), "start-image") || len(fc.graphs) != 1 {
		t.Fatalf("%s %d graphs", s.log(), len(fc.graphs))
	}
	want, _ := workflowGraph("qwen-image", "a lighthouse at dusk", 768, 512, 4, 11)
	var wantJSON, gotJSON any
	wb, _ := json.Marshal(want)
	gb, _ := json.Marshal(fc.graphs[0])
	json.Unmarshal(wb, &wantJSON)
	json.Unmarshal(gb, &gotJSON)
	if !reflect.DeepEqual(wantJSON, gotJSON) {
		t.Errorf("ComfyUI got\n%s\nwant\n%s", gb, wb)
	}
	if code, _, _ := postImage(t, hs.URL, `{"model":"klein","prompt":"x"}`); code != 404 {
		t.Errorf("klein on a Mac server: %d", code)
	}
	// and chat and image never run together on the Mac either: the chat engine is stopped first
	m.Unload()
	m.Load("cyber", "llamacpp")
	postImage(t, hs.URL, `{"prompt":"x","seed":1}`)
	if !strings.HasSuffix(s.log(), "stop-chat,gpu-wait,start-image") {
		t.Errorf("one slot: %s", s.log())
	}
}

func TestDefaultImageModel(t *testing.T) {
	reg := testRegistry(t)
	cuda := &Server{Reg: reg, Host: strataBox}
	if cuda.defaultImage() != "klein" {
		t.Errorf("cuda: %s", cuda.defaultImage())
	}
	mac := &Server{Reg: reg, Host: macBox}
	if mac.defaultImage() != "qwen-image" {
		t.Errorf("mac: %s", mac.defaultImage())
	}
}

// ComfyUI starts on the loopback and :15242 on every OS; the Mac's from ~/ComfyUI with its .venv.
func TestComfyLaunchPerServer(t *testing.T) {
	reg, home := registryWithFiles(t)
	if _, err := comfyLaunchFor(home, reg, "metal"); err == nil || !strings.Contains(err.Error(), "run lai setup") {
		t.Errorf("not set up: %v", err)
	}
	py := filepath.Join(home, "ComfyUI", ".venv", "bin", "python")
	os.MkdirAll(filepath.Dir(py), 0o755)
	os.WriteFile(py, nil, 0o755)
	os.WriteFile(filepath.Join(home, "ComfyUI", "main.py"), nil, 0o644)
	l, err := comfyLaunchFor(home, reg, "metal")
	want := []string{"main.py", "--listen", "127.0.0.1", "--port", "15242", "--disable-auto-launch"}
	if err != nil || l.python != py || l.dir != filepath.Join(home, "ComfyUI") || !reflect.DeepEqual(l.args, want) || l.prepare != nil {
		t.Errorf("%+v %v", l, err)
	}
	// a CUDA server: the lai-managed install with the models directory
	if _, err := comfyLaunchFor(home, reg, "cuda"); err == nil || !strings.Contains(err.Error(), "lai setup --image") {
		t.Errorf("%v", err)
	}
	p := comfyPaths(home)
	os.MkdirAll(filepath.Dir(p.python), 0o755)
	os.MkdirAll(p.comfy, 0o755)
	os.WriteFile(p.python, nil, 0o755)
	os.WriteFile(filepath.Join(p.comfy, "main.py"), nil, 0o644)
	l, err = comfyLaunchFor(home, reg, "cuda")
	if err != nil || l.prepare == nil || l.python != p.python || strings.Join(l.args, " ") !=
		"main.py --listen 127.0.0.1 --port 15242 --extra-model-paths-config "+p.yaml+" --output-directory "+p.output+" --disable-auto-launch" {
		t.Errorf("%+v %v", l, err)
	}
}

func TestPromptPageAtRoot(t *testing.T) {
	srv, _ := startServer(t, testRegistry(t), macBox)
	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") ||
		!strings.Contains(string(b), "/lai/image") || strings.Contains(string(b), "/gen") || strings.Contains(string(b), "/img/") {
		t.Errorf("%d %s", resp.StatusCode, b)
	}
	if r, _ := http.Get(srv.URL + "/nope"); r.StatusCode != 404 {
		t.Errorf("other paths are not the page: %d", r.StatusCode)
	}
}

// --- OpenCode: one provider per host

func readOpencode(t *testing.T, p string) map[string]struct {
	Name    string
	Options map[string]any
	Models  map[string]map[string]any
} {
	t.Helper()
	var cfg struct {
		Provider map[string]struct {
			Name    string
			Options map[string]any
			Models  map[string]map[string]any
		}
	}
	b, _ := os.ReadFile(p)
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg.Provider
}

func ocHosts() []ocHost {
	chat := func(k string, engine string, vision bool) ModelInfo {
		return ModelInfo{Key: k, Kind: kindChat, Engine: engine, Vision: vision}
	}
	return []ocHost{
		{HostEntry{"gpu-box", "http://192.168.1.20:15240"}, map[string]ModelInfo{"qwen4": chat("qwen4", "strata", true), "cyber": chat("cyber", "strata", false),
			"uncensored": chat("uncensored", "strata", false), "klein": {Key: "klein", Kind: kindImage}}, true},
		{HostEntry{"mac", "http://127.0.0.1:15240"}, map[string]ModelInfo{"cyber": chat("cyber", "llamacpp", false), "uncensored": chat("uncensored", "llamacpp", false)}, true},
	}
}

func TestOpencodeProviderPerHost(t *testing.T) {
	reg := testRegistry(t)
	p := filepath.Join(t.TempDir(), "opencode.json")
	if _, err := mergeOpencode(reg, p, ocHosts(), true); err != nil {
		t.Fatal(err)
	}
	prov := readOpencode(t, p)
	gb, mac := prov["gpu-box"], prov["mac"]
	if gb.Options["baseURL"] != "http://192.168.1.20:15240/v1" || mac.Options["baseURL"] != "http://127.0.0.1:15240/v1" ||
		gb.Options["timeout"] != float64(600000) || gb.Name != "gpu-box (lai server)" {
		t.Errorf("providers %+v %+v", gb, mac)
	}
	if len(prov) != 2 || len(gb.Models) != 3 || len(mac.Models) != 2 || gb.Models["qwen4"] == nil || mac.Models["qwen4"] != nil {
		t.Errorf("models: %d providers, gpu-box %v, mac %v", len(prov), gb.Models, mac.Models)
	}
	// what each host runs decides the entry: the strata build of uncensored has 64K context, the llamacpp one 32K
	ctx := func(m map[string]any) float64 { return m["limit"].(map[string]any)["context"].(float64) }
	if ctx(gb.Models["qwen4-uncensored"]) != 65536 || ctx(mac.Models["qwen4-uncensored"]) != 32768 {
		t.Errorf("contexts %v %v", gb.Models["qwen4-uncensored"], mac.Models["qwen4-uncensored"])
	}
	if gb.Models["qwen4"]["attachment"] != true || mac.Models["qwen4-cyber"]["attachment"] != nil || gb.Models["qwen4-cyber"]["attachment"] != nil {
		t.Errorf("image input only where the host reads pictures: %v", gb.Models)
	}
	if added, _ := mergeOpencode(reg, p, ocHosts(), true); len(added) != 0 {
		t.Errorf("second run adds %v", added)
	}
}

func TestOpencodeKeepsUserEntriesAndFollowsLaiOnes(t *testing.T) {
	reg := testRegistry(t)
	p := filepath.Join(t.TempDir(), "opencode.json")
	os.WriteFile(p, []byte(`{"other":1,"provider":{
	  "gpu-box":{"npm":"x","name":"My box","options":{"baseURL":"http://elsewhere/v1","timeout":5},"models":{"inkling":{"name":"Inkling"},"qwen4-cyber":{"name":"mine"}}},
	  "openai":{"npm":"y"}}}`), 0o644)
	mergeOpencode(reg, p, ocHosts(), true)
	prov := readOpencode(t, p)
	gb := prov["gpu-box"]
	if gb.Options["baseURL"] != "http://elsewhere/v1" || gb.Options["timeout"] != float64(5) || gb.Models["inkling"] == nil || gb.Models["qwen4-cyber"]["name"] != "mine" || gb.Models["qwen4"] == nil {
		t.Errorf("user's own provider changed: %+v", gb)
	}
	if prov["openai"].Name != "" || prov["mac"].Options["baseURL"] == nil {
		t.Errorf("%+v", prov)
	}
	if b, _ := os.ReadFile(p); !strings.Contains(string(b), `"other": 1`) {
		t.Error("foreign keys lost")
	}
	// a lai-written provider follows the host's address
	os.WriteFile(p, []byte(`{"provider":{"mac":{"npm":"x","name":"mac (lai server)","options":{"baseURL":"http://old:15240/v1","timeout":1}}}}`), 0o644)
	mergeOpencode(reg, p, ocHosts()[1:], true)
	if got := readOpencode(t, p)["mac"].Options["baseURL"]; got != "http://127.0.0.1:15240/v1" {
		t.Errorf("baseURL %v", got)
	}
}

// The local/pc providers lai wrote before hosts.toml are replaced by the host-named ones.
func TestOpencodeReplacesOldLocalAndPcProviders(t *testing.T) {
	reg := testRegistry(t)
	p := filepath.Join(t.TempDir(), "opencode.json")
	old := `{"provider":{
	  "local":{"npm":"@ai-sdk/openai-compatible","name":"Local (llama.cpp)","options":{"baseURL":"http://127.0.0.1:15240/v1","timeout":600000},
	     "models":{"qwen4-cyber":{"name":"Qwen4 (lai chat cyber)"}}},
	  "pc":{"npm":"@ai-sdk/openai-compatible","name":"PC (lai server)","options":{"baseURL":"http://192.168.1.20:15240/v1"},
	     "models":{"qwen4":{"name":"Qwen4 (lai chat qwen4)"},"qwen4-uncensored-gsq":{"name":"Qwen4 (lai chat uncensored)"}}}}}`
	os.WriteFile(p, []byte(old), 0o644)
	added, err := mergeOpencode(reg, p, ocHosts(), true)
	if err != nil {
		t.Fatal(err)
	}
	prov := readOpencode(t, p)
	if _, ok := prov["local"]; ok {
		t.Error("old local provider stays")
	}
	if _, ok := prov["pc"]; ok {
		t.Error("old pc provider stays")
	}
	if prov["gpu-box"].Models["qwen4"] == nil || prov["mac"].Models["qwen4-cyber"] == nil || !contains(added, "removed provider local (replaced by one per host)") {
		t.Errorf("%v %v", added, prov)
	}
	// a host that carries the old name reuses the provider
	os.WriteFile(p, []byte(old), 0o644)
	named := []ocHost{{HostEntry{"pc", "http://192.168.1.20:15240"}, ocHosts()[0].Models, true}, {HostEntry{"local", "http://127.0.0.1:15240"}, ocHosts()[1].Models, true}}
	mergeOpencode(reg, p, named, true)
	prov = readOpencode(t, p)
	if prov["pc"].Models["qwen4-uncensored-gsq"] == nil || prov["pc"].Models["qwen4-uncensored"] == nil || prov["local"].Models["qwen4-cyber"] == nil {
		t.Errorf("%+v", prov)
	}
	// user models in an old provider keep it; an offline host changes nothing and takes nothing away
	os.WriteFile(p, []byte(`{"provider":{"local":{"npm":"x","name":"Local (llama.cpp)","models":{"mine":{"name":"Mine"}}}}}`), 0o644)
	mergeOpencode(reg, p, ocHosts(), true)
	if readOpencode(t, p)["local"].Models["mine"] == nil {
		t.Error("a provider with the user's own models must stay")
	}
	os.WriteFile(p, []byte(old), 0o644)
	offline := []ocHost{{HostEntry{"gpu-box", "http://x:1"}, nil, false}}
	if added, _ := mergeOpencode(reg, p, offline, true); len(added) != 0 {
		t.Errorf("offline hosts: %v", added)
	}
	if b, _ := os.ReadFile(p); string(b) != old {
		t.Error("nothing is written when no host answered")
	}
}

// --- autostart (opt-in): what lai writes or prints

func TestServerAdminCommandGolden(t *testing.T) {
	// tailnet: the task starts `server --listen tailscale` and the firewall opens for the tailnet range only
	want := `$a = New-ScheduledTaskAction -Execute 'C:\Users\me\bin\lai.exe' -Argument 'server --listen tailscale'; ` +
		`$t = New-ScheduledTaskTrigger -AtStartup; ` +
		`$p = New-ScheduledTaskPrincipal -UserId 'GPUBOX\me' -LogonType S4U; ` +
		`$s = New-ScheduledTaskSettingsSet -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1) -ExecutionTimeLimit (New-TimeSpan -Seconds 0) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries; ` +
		`Register-ScheduledTask -TaskName 'lai server' -Action $a -Trigger $t -Principal $p -Settings $s -Force; ` +
		`Remove-NetFirewallRule -DisplayName 'lai server' -ErrorAction SilentlyContinue; ` +
		`New-NetFirewallRule -DisplayName 'lai server' -Direction Inbound -Action Allow -Protocol TCP -LocalPort 15240 -RemoteAddress 100.64.0.0/10 -Profile Any; ` +
		`Start-ScheduledTask -TaskName 'lai server'`
	if got := serverAdminCommand(`GPUBOX\me`, `C:\Users\me\bin\lai.exe`, "tailscale"); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	// no listen flag: this machine only, no firewall rule
	plain := serverAdminCommand("me", `C:\a\lai.exe`, "")
	if !strings.Contains(plain, "-Argument 'server';") || strings.Contains(plain, "FirewallRule") {
		t.Errorf("%s", plain)
	}
	if lan := serverAdminCommand("me", `C:\a\lai.exe`, "0.0.0.0:15240"); !strings.Contains(lan, "-Argument 'server --listen 0.0.0.0:15240'") || strings.Contains(lan, "New-NetFirewallRule") {
		t.Errorf("a LAN listener is the owner's firewall decision: %s", lan)
	}
	if strings.Contains(serverAdminCommand("O'Neil", `C:\a\lai.exe`, ""), "'O'Neil'") {
		t.Error("quote not escaped")
	}
}

func TestLaunchAgentAndSystemdUnit(t *testing.T) {
	plist := launchAgentPlist("/Users/me/.local/bin/lai", "tailscale", "/Users/me/.cache/lai/server.log")
	for _, s := range []string{"<key>Label</key><string>local.lai-server</string>",
		"<array><string>/Users/me/.local/bin/lai</string><string>server</string><string>--listen</string><string>tailscale</string></array>",
		"<key>RunAtLoad</key><true/>", "<key>LAI_SUPERVISED</key><string>1</string>", "<key>KeepAlive</key><true/>", "<string>/Users/me/.cache/lai/server.log</string>"} {
		if !strings.Contains(plist, s) {
			t.Errorf("plist lacks %s:\n%s", s, plist)
		}
	}
	if p := launchAgentPlist("/a&b/lai", "", "/l"); !strings.Contains(p, "<array><string>/a&amp;b/lai</string><string>server</string></array>") {
		t.Errorf("%s", p)
	}
	want := "[Unit]\nDescription=lai server\n\n[Service]\nExecStart=/home/me/bin/lai server --listen 0.0.0.0:15240\nEnvironment=LAI_SUPERVISED=1\nRestart=always\nRestartSec=10\n\n[Install]\nWantedBy=default.target\n"
	if got := systemdUnit("/home/me/bin/lai", "0.0.0.0:15240"); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if got := systemdUnit("/home/my user/lai", ""); !strings.Contains(got, `ExecStart="/home/my user/lai" server`+"\n") {
		t.Errorf("%s", got)
	}
}

func errorsAs(err error, target any) bool { return errors.As(err, target) }

// Old long names lai wrote ("… (lai chat cyber)") become the short "cyber · …"; a name the user chose stays.
func TestOpencodeShortensOldLaiNames(t *testing.T) {
	reg := testRegistry(t)
	p := filepath.Join(t.TempDir(), "opencode.json")
	os.WriteFile(p, []byte(`{"provider":{"mac":{"npm":"x","name":"mac (lai server)","options":{"baseURL":"http://127.0.0.1:15240/v1","timeout":1},
	  "models":{"qwen4-cyber":{"name":"Qwen4 Cyber (lai chat cyber)"},"qwen4-uncensored":{"name":"my uncensored"}}}}}`), 0o644)
	mergeOpencode(reg, p, ocHosts()[1:], true)
	m := readOpencode(t, p)["mac"].Models
	if n, _ := m["qwen4-cyber"]["name"].(string); !strings.HasPrefix(n, "cyber · ") {
		t.Errorf("old lai name not shortened: %q", n)
	}
	if m["qwen4-uncensored"]["name"] != "my uncensored" {
		t.Errorf("user's name changed: %v", m["qwen4-uncensored"]["name"])
	}
}
