package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// fakeOpenAI answers /v1/chat/completions with the given SSE data lines and records every request body.
type fakeOpenAI struct {
	mu     sync.Mutex
	bodies []struct {
		Model    string
		Messages []message
		Stream   bool
	}
	replies [][]string // one list of SSE data payloads per request (the last one repeats)
}

func (f *fakeOpenAI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Model    string
		Messages []message
		Stream   bool
	}
	json.NewDecoder(r.Body).Decode(&b)
	f.mu.Lock()
	n := len(f.bodies)
	f.bodies = append(f.bodies, b)
	f.mu.Unlock()
	if n >= len(f.replies) {
		n = len(f.replies) - 1
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, d := range f.replies[n] {
		fmt.Fprintf(w, "data: %s\n\n", d)
		w.(http.Flusher).Flush()
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func delta(field, text string) string {
	b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{field: text}}}})
	return string(b)
}

func TestChatOneShotStreamsTokens(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", delta("content", "Hel"))
		w.(http.Flusher).Flush()
		<-release // the first token must be printed before the reply ends
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", delta("content", "lo"))
	}))
	defer srv.Close()
	pr, pw := io.Pipe()
	var info bytes.Buffer
	done := make(chan string)
	go func() {
		ans, err := streamChat(srv.Client(), srv.URL, "cyber", []message{{"user", "hi"}}, pw, &info)
		if err != nil {
			t.Error(err)
		}
		pw.Close()
		done <- ans
	}()
	buf := make([]byte, 3)
	if _, err := io.ReadFull(pr, buf); err != nil || string(buf) != "Hel" {
		t.Fatalf("first token %q %v", buf, err)
	}
	close(release)
	rest, _ := io.ReadAll(pr)
	if got := <-done; got != "Hello" || string(rest) != "lo\n" {
		t.Errorf("answer %q rest %q", got, rest)
	}
}

func TestChatReasoningOnlyReplyIsNotEmpty(t *testing.T) {
	f := &fakeOpenAI{replies: [][]string{{delta("reasoning_content", "let me "), delta("reasoning_content", "think")}}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	var out, info bytes.Buffer
	ans, err := streamChat(srv.Client(), srv.URL, "m", []message{{"user", "q"}}, &out, &info)
	if err != nil || out.String() != "let me think\n" || ans != "let me think" {
		t.Errorf("%q %q %v", out.String(), ans, err)
	}
	// with an answer after the thinking, the thinking stays out of the output
	f.replies = [][]string{{delta("reasoning_content", "hmm"), delta("content", "42")}}
	out.Reset()
	if ans, err = streamChat(srv.Client(), srv.URL, "m", []message{{"user", "q"}}, &out, &info); err != nil || out.String() != "42\n" || ans != "42" {
		t.Errorf("%q %q %v", out.String(), ans, err)
	}
	// nothing at all is an error
	f.replies = [][]string{{}}
	if _, err = streamChat(srv.Client(), srv.URL, "m", []message{{"user", "q"}}, &out, &info); err == nil {
		t.Error("empty reply must fail")
	}
}

func TestChatServerErrorIsShown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 409, map[string]string{"error": "busy with qwen4"})
	}))
	defer srv.Close()
	_, err := streamChat(srv.Client(), srv.URL, "m", []message{{"user", "q"}}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "busy with qwen4") || !strings.Contains(err.Error(), "409") {
		t.Errorf("%v", err)
	}
}

func TestChatREPLKeepsHistoryAndResets(t *testing.T) {
	f := &fakeOpenAI{replies: [][]string{{delta("content", "one")}, {delta("content", "two")}, {delta("content", "three")}, {delta("content", "four")}}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	var out, info bytes.Buffer
	in := strings.NewReader("first\n\nsecond\n/reset\nthird\n/exit\nnever sent\n")
	if err := chatREPL(srv.Client(), HostEntry{"gpu-box", srv.URL}, "cyber", in, &out, &info, false); err != nil {
		t.Fatal(err)
	}
	if len(f.bodies) != 3 {
		t.Fatalf("%d requests (blank line and text after /exit are not sent)", len(f.bodies))
	}
	want := [][]message{
		{{"user", "first"}},
		{{"user", "first"}, {"assistant", "one"}, {"user", "second"}},
		{{"user", "third"}}, // after /reset
	}
	for i, b := range f.bodies {
		if !reflect.DeepEqual(b.Messages, want[i]) || b.Model != "cyber" || !b.Stream {
			t.Errorf("request %d: %+v", i, b)
		}
	}
	if out.String() != "one\ntwo\nthree\n" {
		t.Errorf("out %q", out.String())
	}
	// EOF ends it too
	if err := chatREPL(srv.Client(), HostEntry{"gpu-box", srv.URL}, "cyber", strings.NewReader("x\n"), io.Discard, io.Discard, false); err != nil {
		t.Error(err)
	}
}

// lai chat goes to the host that has the model; an image model or an unknown name fails before any request.
func TestChatErrorsBeforeAnyRequest(t *testing.T) {
	reg := testRegistry(t)
	home := t.TempDir()
	setHosts(t, home, "[hosts.dead]\nurl = \"http://127.0.0.1:1\"\n")
	if err := runChat(reg, home, []string{"qwen-image", "hi"}); err == nil || !strings.Contains(err.Error(), "image model") {
		t.Errorf("image model: %v", err)
	}
	if err := runChat(reg, home, []string{"nope", "hi"}); err == nil || !strings.Contains(err.Error(), "unknown chat model") {
		t.Errorf("unknown: %v", err)
	}
	if err := runChat(reg, home, nil); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("no model: %v", err)
	}
}

// registryWithFiles loads the embedded registry under a fresh home and creates the given files (relative to home).
func registryWithFiles(t *testing.T, rels ...string) (*Registry, string) {
	t.Helper()
	home := t.TempDir()
	reg, err := LoadRegistry(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range rels {
		p := filepath.Join(home, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("x"), 0o644)
	}
	return reg, home
}

const (
	cyberShard1 = "models/qwen4-cyber/Qwen4-35B-A3B-Cyber-GSQ-RCO-IQ3_XXS-00001-of-00002.gguf"
	cyberShard2 = "models/qwen4-cyber/Qwen4-35B-A3B-Cyber-GSQ-RCO-IQ3_XXS-00002-of-00002.gguf"
)

func TestSetupTodoPerServer(t *testing.T) {
	reg, _ := registryWithFiles(t)
	if got, want := reg.todoModels("llamacpp", "metal"), []string{"cyber", "uncensored", "qwen-image"}; !reflect.DeepEqual(got, want) {
		t.Errorf("metal + llamacpp todo %v, want %v (no qwen4, no klein/zimage)", got, want)
	}
	if got, want := reg.todoModels("strata", "cuda"), []string{"cyber", "qwen4", "uncensored", "klein", "zimage"}; !reflect.DeepEqual(got, want) {
		t.Errorf("cuda + strata todo %v, want %v (uncensored is its strata build; no qwen-image)", got, want)
	}
	// cyber's drafter lives in the uncensored dir: Strata (no drafter) is complete without it, llama.cpp is not
	reg, _ = registryWithFiles(t, cyberShard1, cyberShard2)
	if got := reg.todoModels("strata", "cuda"); contains(got, "cyber") {
		t.Errorf("cyber is complete for strata: %v", got)
	}
	if got := reg.todoModels("llamacpp", "metal"); !contains(got, "cyber") {
		t.Errorf("cyber still needs its drafter for llamacpp: %v", got)
	}
	// and the llamacpp files do not make the strata build look done
	if got := reg.todoModels("strata", "cuda"); !contains(got, "uncensored") {
		t.Errorf("%v", got)
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// startServer runs a lai server over reg (fake engine) for one engine/GPU profile.
func startServer(t *testing.T, reg *Registry, host Host) (*httptest.Server, *Manager) {
	t.Helper()
	eng := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(eng.Close)
	target, _ := url.Parse(eng.URL)
	m, _ := newTestManager(&fakeStarter{})
	srv := httptest.NewServer(newServer(m, reg, host, target).Handler())
	t.Cleanup(srv.Close)
	return srv, m
}

func TestLaiModelsEndpoint(t *testing.T) {
	reg, _ := registryWithFiles(t, cyberShard1, cyberShard2)
	srv, m := startServer(t, reg, Host{Engine: "strata", GPU: "cuda", IdleMinutes: 20})
	get := func() map[string]ModelInfo {
		ms, err := fetchModels(HostEntry{"gpu-box", srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]ModelInfo{}
		for _, mi := range ms {
			out[mi.Key] = mi
		}
		return out
	}
	got := get()
	if mi := got["cyber"]; !mi.Downloaded || mi.Loaded || mi.Engine != "strata" || mi.Kind != "chat" {
		t.Errorf("cyber %+v", mi)
	}
	if mi := got["qwen4"]; mi.Downloaded || !mi.Vision {
		t.Errorf("qwen4 %+v", mi)
	}
	if mi, ok := got["uncensored"]; !ok || mi.Downloaded || mi.Engine != "strata" {
		t.Errorf("uncensored runs here as its strata build: %+v", mi)
	}
	if _, ok := got["uncensored-gsq"]; ok {
		t.Error("the build is listed under the model's name")
	}
	if mi, ok := got["klein"]; !ok || mi.Kind != "image" || mi.Downloaded {
		t.Errorf("klein %+v", mi)
	}
	if _, ok := got["qwen-image"]; ok {
		t.Error("a CUDA server does not make the Mac server's pictures")
	}
	if err := m.Load("cyber", "strata"); err != nil {
		t.Fatal(err)
	}
	if !get()["cyber"].Loaded || get()["qwen4"].Loaded {
		t.Errorf("loaded flags %+v", get())
	}
	m.Unload()
	if err := m.Load("uncensored-gsq", "strata"); err != nil {
		t.Fatal(err)
	}
	if !get()["uncensored"].Loaded {
		t.Errorf("the loaded build marks the model's name: %+v", get()["uncensored"])
	}
}

// A Mac server (llamacpp + metal) runs what llamacpp has settings for and the Home-layout picture model.
func TestLaiModelsOnAMacServer(t *testing.T) {
	reg, _ := registryWithFiles(t)
	srv, _ := startServer(t, reg, Host{Engine: "llamacpp", GPU: "metal", IdleMinutes: 20})
	ms, err := fetchModels(HostEntry{"mac", srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, mi := range ms {
		keys = append(keys, mi.Key)
	}
	if want := []string{"cyber", "uncensored", "qwen-image"}; !reflect.DeepEqual(keys, want) {
		t.Errorf("%v, want %v (no qwen4: needs cuda; no klein/zimage: CUDA layout)", keys, want)
	}
}

func TestModelsTable(t *testing.T) {
	reg := testRegistry(t)
	results := []hostModels{
		{Host: HostEntry{"gpu-box", "http://gpu-box:15240"}, Models: map[string]ModelInfo{
			"qwen4":      {Key: "qwen4", Kind: "chat", Downloaded: true, Loaded: true, Vision: true},
			"cyber":      {Key: "cyber", Kind: "chat", Downloaded: true},
			"uncensored": {Key: "uncensored", Kind: "chat"},
			"klein":      {Key: "klein", Kind: "image", Downloaded: true},
			"zimage":     {Key: "zimage", Kind: "image"},
		}},
		{Host: HostEntry{"mac", "http://127.0.0.1:15240"}, Models: map[string]ModelInfo{
			"cyber": {Key: "cyber", Kind: "chat", Downloaded: true}, "qwen-image": {Key: "qwen-image", Kind: "image"},
		}},
		{Host: HostEntry{"away", "http://away:15240"}, Err: offlineError{errors.New("dial")}},
	}
	var b bytes.Buffer
	printModels(&b, reg, results)
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if want := "MODEL|KIND|GPU-BOX|MAC|AWAY|OPENCODE"; strings.Join(regexpSpaces.Split(lines[0], -1), "|") != want {
		t.Errorf("header %q", lines[0])
	}
	rows := map[string][]string{}
	for _, l := range lines[1:] {
		rows[strings.Fields(l)[0]] = strings.Split(regexpSpaces.ReplaceAllString(l, "|"), "|")
	}
	for k, want := range map[string]string{
		"qwen4":      "qwen4|chat|ready (loaded)|-|?|gpu-box/qwen4 (+images)",
		"cyber":      "cyber|chat|downloaded|downloaded|?|gpu-box/qwen4-cyber, mac/qwen4-cyber",
		"uncensored": "uncensored|chat|not downloaded|-|?|gpu-box/qwen4-uncensored",
		"qwen-image": "qwen-image|image|-|not downloaded|?|lai img --model qwen-image",
		"klein":      "klein|image|downloaded|-|?|lai img --model klein",
	} {
		if got := strings.Join(rows[k], "|"); got != want {
			t.Errorf("%s:\n got %s\nwant %s", k, got, want)
		}
	}
	if _, ok := rows["uncensored-gsq"]; ok {
		t.Error("a build another model names is not a row")
	}
	if last := lines[len(lines)-1]; last != "away: offline" {
		t.Errorf("one line for the host that does not answer, got %q", last)
	}
}

// Fresh machine, no config: the one host is local; models says there is no server and how to start one.
func TestModelsNoServerSaysHowToStart(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	var b bytes.Buffer
	printModels(&b, testRegistry(t), fetchAll([]HostEntry{{"local", url}}))
	want := "local: no server at " + strings.TrimPrefix(url, "http://") + ": start one with: lai server\n"
	if b.String() != want {
		t.Errorf("got %q, want %q (no table when nothing answers)", b.String(), want)
	}
	// the same host name through the command, with no hosts.toml: the implicit local host
	set, _ := LoadHosts(t.TempDir())
	if len(set.List) != 1 || set.List[0] != (HostEntry{"local", "http://127.0.0.1:15240"}) {
		t.Errorf("implicit host %+v", set.List)
	}
}

func TestRegistryRefusesBadVariants(t *testing.T) {
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, ".config", "lai"), 0o755)
	for _, toml := range []string{"[chat.a]\nvariants = { strata = \"nope\" }\n", "[chat.a]\nvariants = { strata = \"a\" }\n", "[chat.a]\npc = \"nope\"\n",
		"[chat.a]\nvariants = { vllm = \"b\" }\n[chat.b]\n"} {
		os.WriteFile(filepath.Join(home, ".config", "lai", "models.toml"), []byte(toml), 0o644)
		if _, err := LoadRegistry(home); err == nil || !strings.Contains(err.Error(), "variants") {
			t.Errorf("%q: %v", toml, err)
		}
	}
}

var regexpSpaces = regexp.MustCompile(`\s{2,}`)

func TestOursKnowsEngineNamesAsLsofAndWindowsPrintThem(t *testing.T) {
	for _, n := range []string{"llama-server", "llama-ser", "LLAMA-SERVER.EXE", "bel-server", "python3.12", "lai"} {
		if !ours(n) {
			t.Errorf("%s is lai's", n)
		}
	}
	for _, n := range []string{"chrome", "sshd", "nginx", ""} {
		if ours(n) {
			t.Errorf("%s is not lai's", n)
		}
	}
}
