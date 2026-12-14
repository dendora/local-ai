package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testRegistry(t *testing.T) *Registry {
	t.Helper()
	home := t.TempDir() // no ~/.config/lai override there, so the embedded models.toml is used
	r, err := LoadRegistry(home)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRegistryExpandsHomeAndDest(t *testing.T) {
	home := t.TempDir()
	r, _ := LoadRegistry(home)
	c := r.Chat["cyber"]
	if c.Dir != filepath.Join(home, "models/qwen4-cyber") {
		t.Errorf("dir = %s", c.Dir)
	}
	if got := c.paths()[1]; !strings.HasSuffix(got, "IQ3_XXS-00002-of-00002.gguf") {
		t.Errorf("url basename not used: %s", got)
	}
	var found bool
	for _, lf := range mustItem(t, r, "qwen-image").Files {
		if lf.Path == filepath.Join(home, "ComfyUI/models/diffusion_models/qwen-image-2.1-uncensored-omni-Q4_K_M.gguf") {
			found = true
			if !strings.HasSuffix(lf.File.URL, "qwen-image-2.1-step90000-Q4_K_M.gguf") {
				t.Errorf("url = %s", lf.File.URL)
			}
		}
	}
	if !found {
		t.Error("dest not used for the diffusion model")
	}
	for _, it := range r.Items() {
		for _, lf := range it.Files {
			if len(lf.File.SHA256) != 64 {
				t.Errorf("%s: bad sha256 %q", it.Key, lf.File.SHA256)
			}
		}
	}
	if _, err := r.Run("nope", "llamacpp"); err == nil || !strings.Contains(err.Error(), "cyber") {
		t.Errorf("want unknown-model error listing models, got %v", err)
	}
}

func mustItem(t *testing.T, r *Registry, k string) Item {
	it, err := r.Item(k)
	if err != nil {
		t.Fatal(err)
	}
	return it
}

// Expected lines are the current qwen4-serve exec, with $HOME and CTX filled in.
func TestLlamaArgsMatchQwen4Serve(t *testing.T) {
	home := t.TempDir()
	r, _ := LoadRegistry(home)
	tail := "--jinja --temp 1.0 --top-p 0.95 --top-k 20 --min-p 0 --host 127.0.0.1 --port 15240"
	mtp := "-md " + home + "/models/qwen4-uncensored/mtp-Qwen4-35B-A3B-Uncensored-Q4_K_M.gguf --spec-type draft-mtp --spec-draft-n-max 2"
	head := "--load-mode mmap --lazy-mode on -ot per_layer_token_embd=CPU"
	cases := map[string]string{
		"cyber":      "-m " + home + "/models/qwen4-cyber/Qwen4-35B-A3B-Cyber-GSQ-RCO-IQ3_XXS-00001-of-00002.gguf " + head + " " + mtp + " -c 65536 " + tail,
		"uncensored": "-m " + home + "/models/qwen4-uncensored/OpenUncensored_Qwen4-35B-A3B-Uncensored-IQ3_XXS.gguf " + head + " " + mtp + " -c 32768 " + tail,
	}
	for name, want := range cases {
		run, err := r.Run(name, "llamacpp")
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Join(llamacpp{}.Args(run, Opts{Ctx: run.Chat.Ctx, Port: 15240, GPU: "metal"}), " ")
		if got != want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, want)
		}
	}
	run, _ := r.Run("cyber", "llamacpp")
	got := llamacpp{}.Args(run, Opts{Ctx: 1000, Port: 9000, Extra: []string{"--foo"}, GPU: "metal"})
	if got[len(got)-1] != "--foo" || !strings.Contains(strings.Join(got, " "), "-c 1000 ") {
		t.Errorf("ctx/extra not applied: %v", got)
	}
}

func TestGraphMatchesQimg(t *testing.T) {
	b, err := os.ReadFile("testdata/graph.json") // generated from qimg.py graph("a lighthouse at dusk", 768, 512, 4, 11)
	if err != nil {
		t.Fatal(err)
	}
	var want any
	json.Unmarshal(b, &want)
	var got any
	gb, _ := json.Marshal(graph("a lighthouse at dusk", 768, 512, 4, 11))
	json.Unmarshal(gb, &got)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("graph differs from qimg.py:\n got %s\nwant %s", gb, b)
	}
}

func fakeEnv(wired int, ports map[int]string) Env {
	return Env{
		PortOwner: func(p int) string { return ports[p] },
		WiredMB:   func() (int, error) { return wired, nil },
	}
}

func TestGuards(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		wantErr string
	}{
		{"ok", fakeEnv(19456, nil).checkChat(15240), ""},
		{"limit just ok", fakeEnv(19000, nil).checkChat(15240), ""},
		{"limit low", fakeEnv(8000, nil).checkChat(15240), "sudo sysctl iogpu.wired_limit_mb=19456"},
		{"port busy", fakeEnv(19456, map[int]string{15240: "llama-server (pid 7)"}).checkChat(15240), "port 15240 busy (llama-server (pid 7))"},
		{"custom port free", fakeEnv(19456, map[int]string{15240: "x (pid 1)"}).checkChat(9000), ""},
		{"comfy running", fakeEnv(19456, map[int]string{8188: "python (pid 9)"}).checkChat(15240), "ComfyUI is running"},
		{"image ok", fakeEnv(100, nil).checkImage(), ""},
		{"image vs chat", fakeEnv(19456, map[int]string{15240: "llama-server (pid 7)"}).checkImage(), "chat model is running"},
		{"image twice", fakeEnv(19456, map[int]string{8188: "python (pid 9)"}).checkImage(), "ComfyUI already running"},
	}
	for _, c := range cases {
		switch {
		case c.wantErr == "" && c.err != nil:
			t.Errorf("%s: unexpected %v", c.name, c.err)
		case c.wantErr != "" && (c.err == nil || !strings.Contains(c.err.Error(), c.wantErr)):
			t.Errorf("%s: got %v, want %q", c.name, c.err, c.wantErr)
		}
	}
	if err := (Env{PortOwner: func(int) string { return "" }, WiredMB: func() (int, error) { return 0, errors.New("boom") }}).checkChat(15240); err == nil {
		t.Error("sysctl failure must refuse")
	}
}

func TestParseLsof(t *testing.T) {
	cmd, pid := parseLsof("p123\ncllama-server\n")
	if cmd != "llama-server" || pid != 123 {
		t.Errorf("%s %d", cmd, pid)
	}
	if _, pid := parseLsof(""); pid != 0 {
		t.Error("empty output must mean free")
	}
}

func TestImgTraversalRejected(t *testing.T) {
	root := t.TempDir()
	out := filepath.Join(root, "output")
	os.Mkdir(out, 0o755)
	os.WriteFile(filepath.Join(out, "a.png"), []byte("png"), 0o644)
	os.WriteFile(filepath.Join(out, "a.txt"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(root, "secret.png"), []byte("s"), 0o644)
	os.Symlink(filepath.Join(root, "secret.png"), filepath.Join(out, "link.png"))
	os.Mkdir(filepath.Join(out, "sub"), 0o755)
	os.WriteFile(filepath.Join(out, "sub", "b.png"), []byte("b"), 0o644)

	for _, name := range []string{"a.png"} {
		if _, ok := imgPath(out, name); !ok {
			t.Errorf("%s should be served", name)
		}
	}
	for _, name := range []string{"../secret.png", "..%2Fsecret.png", "/etc/passwd", "a.txt", "sub/b.png", "link.png", "missing.png", "", "sub"} {
		if p, ok := imgPath(out, name); ok {
			t.Errorf("%q must be rejected, got %s", name, p)
		}
	}
}

func TestWebImgTraversalOverHTTP(t *testing.T) {
	root := t.TempDir()
	out := filepath.Join(root, "output")
	os.Mkdir(out, 0o755)
	os.WriteFile(filepath.Join(out, "a.png"), []byte("png"), 0o644)
	os.WriteFile(filepath.Join(root, "secret.png"), []byte("s"), 0o644)
	srv := httptest.NewServer(webHandler{out, 4})
	defer srv.Close()
	for path, want := range map[string]int{"/img/a.png": 200, "/img/..%2Fsecret.png": 404, "/img/../secret.png": 404} {
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		req.URL.Opaque = "//" + req.URL.Host + path // send the path unmodified
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", path, resp.StatusCode, want)
		}
	}
}

func TestMergeOpencodeKeepsExisting(t *testing.T) {
	r := testRegistry(t)
	p := filepath.Join(t.TempDir(), "opencode.json")
	os.WriteFile(p, []byte(`{"provider":{"local":{"npm":"x","models":{"inkling":{"name":"Inkling"},"qwen4-cyber":{"name":"mine"}}}},"other":1}`), 0o644)
	added, err := mergeOpencode(r, p, "", true)
	if err != nil || !reflect.DeepEqual(added, []string{"local baseURL http://127.0.0.1:15240/v1", "local timeout", "qwen4-uncensored"}) {
		t.Fatalf("added %v, err %v", added, err)
	}
	b, _ := os.ReadFile(p)
	for _, s := range []string{`"inkling"`, `"name": "mine"`, `"other": 1`, `"qwen4-uncensored"`} {
		if !strings.Contains(string(b), s) {
			t.Errorf("missing %s in %s", s, b)
		}
	}
	if added, _ := mergeOpencode(r, p, "", true); len(added) != 0 {
		t.Errorf("second run must add nothing, got %v", added)
	}
}

func TestPullResumesVerifiesAndKeepsGoodFile(t *testing.T) {
	data := []byte(strings.Repeat("0123456789", 1000))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader(data)) // handles Range
	}))
	defer srv.Close()
	sum := sha256.Sum256(data)
	dest := filepath.Join(t.TempDir(), "sub", "f.bin")
	lf := LocalFile{dest, File{URL: srv.URL, SHA256: hex.EncodeToString(sum[:])}}

	os.MkdirAll(filepath.Dir(dest), 0o755)
	os.WriteFile(dest+".part", data[:3000], 0o644) // interrupted earlier
	if err := pullFile(lf, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dest); !bytes.Equal(b, data) {
		t.Fatal("resumed file differs")
	}
	if exists(dest + ".part") {
		t.Error(".part left behind")
	}
	if err := pullFile(lf, nil); err != nil { // verified file stays
		t.Fatal(err)
	}
	lf.File.SHA256 = strings.Repeat("0", 64)
	if err := pullFile(lf, nil); err == nil || !exists(dest) {
		t.Errorf("existing file with wrong sum must error and stay: %v", err)
	}
	os.Remove(dest)
	if err := pullFile(lf, nil); err == nil || exists(dest) || exists(dest+".part") {
		t.Errorf("mismatch on download must delete the partial: %v", err)
	}
}

// A file another model already has (same sha256) is hardlinked, not downloaded; a twin with other bytes is not used.
func TestPullLinksVerifiedTwin(t *testing.T) {
	data := []byte("shared shard")
	sum := sha256.Sum256(data)
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Write(data)
	}))
	defer srv.Close()
	dir := t.TempDir()
	twin, bad := filepath.Join(dir, "a", "s.gguf"), filepath.Join(dir, "c", "s.gguf")
	os.MkdirAll(filepath.Dir(twin), 0o755)
	os.MkdirAll(filepath.Dir(bad), 0o755)
	os.WriteFile(twin, data, 0o644)
	os.WriteFile(bad, []byte("other bytes"), 0o644)
	dest := filepath.Join(dir, "b", "s.gguf")
	lf := LocalFile{dest, File{URL: srv.URL, SHA256: hex.EncodeToString(sum[:])}}
	if err := pullFile(lf, []string{bad, twin}); err != nil {
		t.Fatal(err)
	}
	a, _ := os.Stat(twin)
	b, err := os.Stat(dest)
	if err != nil || !os.SameFile(a, b) || hits != 0 {
		t.Errorf("want a hardlink of the twin and no download (hits %d, err %v)", hits, err)
	}
	// the registry finds twins by sha256 across models
	reg := &Registry{Chat: map[string]Chat{
		"x": {Dir: filepath.Join(dir, "a"), Files: []File{{URL: "u1", SHA256: lf.File.SHA256, Dest: "s.gguf"}}},
		"y": {Dir: filepath.Join(dir, "b"), Files: []File{{URL: "u2", SHA256: lf.File.SHA256, Dest: "s.gguf"}}},
	}}
	if got := reg.twins(lf); len(got) != 1 || got[0] != twin {
		t.Errorf("twins %v", got)
	}
}

// Golden: the exact llama-server argv of today, as slices. Must stay identical on the Mac.
func TestGoldenLlamaArgv(t *testing.T) {
	home := t.TempDir()
	r, _ := LoadRegistry(home)
	tail := []string{"--jinja", "--temp", "1.0", "--top-p", "0.95", "--top-k", "20", "--min-p", "0", "--host", "127.0.0.1", "--port", "15240"}
	head := []string{"--load-mode", "mmap", "--lazy-mode", "on", "-ot", "per_layer_token_embd=CPU"}
	mtp := []string{"-md", home + "/models/qwen4-uncensored/mtp-Qwen4-35B-A3B-Uncensored-Q4_K_M.gguf", "--spec-type", "draft-mtp", "--spec-draft-n-max", "2"}
	build := func(model string, ctxN int) []string {
		run, err := r.Run(model, "llamacpp")
		if err != nil {
			t.Fatal(err)
		}
		return llamacpp{}.Args(run, Opts{Ctx: ctxN, Port: 15240, GPU: "metal"})
	}
	cat := func(parts ...[]string) []string {
		var out []string
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	want := map[string][]string{
		"cyber":      cat([]string{"-m", home + "/models/qwen4-cyber/Qwen4-35B-A3B-Cyber-GSQ-RCO-IQ3_XXS-00001-of-00002.gguf"}, head, mtp, []string{"-c", "65536"}, tail),
		"uncensored": cat([]string{"-m", home + "/models/qwen4-uncensored/OpenUncensored_Qwen4-35B-A3B-Uncensored-IQ3_XXS.gguf"}, head, mtp, []string{"-c", "32768"}, tail),
	}
	for name, w := range want {
		ctx := 65536
		if name == "uncensored" {
			ctx = 32768
		}
		if got := build(name, ctx); !reflect.DeepEqual(got, w) {
			t.Errorf("%s argv changed:\n got %q\nwant %q", name, got, w)
		}
	}
}

// A download that stops sending (no error, no EOF) is cut after stallTimeout and resumed.
func TestPullResumesAfterStall(t *testing.T) {
	data := []byte(strings.Repeat("abcdefghij", 1000))
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 { // first request: half the file, then hang
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.Write(data[:len(data)/2])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader(data))
	}))
	defer srv.Close()
	old := stallTimeout
	stallTimeout = 200 * time.Millisecond
	defer func() { stallTimeout = old }()
	sum := sha256.Sum256(data)
	dest := filepath.Join(t.TempDir(), "f.bin")
	if err := pullFile(LocalFile{dest, File{URL: srv.URL, SHA256: hex.EncodeToString(sum[:])}}, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dest); !bytes.Equal(b, data) {
		t.Fatal("file differs after stall + resume")
	}
	if calls.Load() != 2 {
		t.Errorf("want 2 requests (stall, resume), got %d", calls.Load())
	}
}

func TestRegistryRefusesUnpinnedHuggingFaceURL(t *testing.T) {
	r := &Registry{Chat: map[string]Chat{"x": {Files: []File{{URL: "https://huggingface.co/a/b/resolve/main/f.gguf"}}}}}
	if err := r.checkPinned(); err == nil {
		t.Error("main must be refused")
	}
	r.Chat["x"].Files[0] = File{URL: "https://huggingface.co/a/b/resolve/" + strings.Repeat("ab", 20) + "/f.gguf"}
	if err := r.checkPinned(); err != nil {
		t.Error(err)
	}
	if _, err := LoadRegistry(t.TempDir()); err != nil { // the shipped registry is pinned
		t.Error(err)
	}
}
