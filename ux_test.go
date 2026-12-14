package main

import (
	"bytes"
	"encoding/json"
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
	if err := chatREPL(srv.Client(), srv.URL, "cyber", in, &out, &info, false); err != nil {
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
	if err := chatREPL(srv.Client(), srv.URL, "cyber", strings.NewReader("x\n"), io.Discard, io.Discard, false); err != nil {
		t.Error(err)
	}
}

func TestChatRoute(t *testing.T) {
	reg := testRegistry(t)
	pcHost := Host{Server: "http://sdnspc:15240"}
	for _, c := range []struct {
		name       string
		host       Host
		model      string
		pc, local  bool
		want, fail string
	}{
		{"pc model with server goes to the pc", pcHost, "cyber", false, false, pcHost.Server, ""},
		{"uncensored has a pc build", pcHost, "uncensored", false, false, pcHost.Server, ""},
		{"--local forces the Mac", pcHost, "cyber", false, true, "", ""},
		{"no server: local", Host{}, "cyber", false, false, "", ""},
		{"pc-only model with server", pcHost, "qwen4", false, false, pcHost.Server, ""},
		{"pc-only model without server", Host{}, "qwen4", false, false, "", "runs on the PC"},
		{"--pc without server", Host{}, "cyber", true, false, "", "--pc needs a lai server"},
		{"--pc and --local", pcHost, "cyber", true, true, "", "exclude"},
		{"--pc, model has no pc settings", pcHost, "qwen-image", true, false, "", "image model"},
		{"unknown", pcHost, "nope", false, false, "", "unknown chat model"},
	} {
		got, err := chatRoute(reg, c.host, c.model, c.pc, c.local)
		if c.fail != "" {
			if err == nil || !strings.Contains(err.Error(), c.fail) {
				t.Errorf("%s: err %v, want %q", c.name, err, c.fail)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: %q %v, want %q", c.name, got, err, c.want)
		}
	}
}

func TestChatRefusesServerFlags(t *testing.T) {
	reg := testRegistry(t)
	for _, args := range [][]string{
		{"cyber", "--ctx", "8192"}, {"cyber", "-ctx=8192"}, {"cyber", "--port", "1"}, {"cyber", "hi", "--engine", "strata"}, {"cyber", "--", "--foo"},
	} {
		err := runChat(reg, t.TempDir(), args)
		if err == nil || !strings.Contains(err.Error(), "use lai serve") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestServeIsRegisteredAndKeepsChatUsage(t *testing.T) {
	if _, ok := commands["serve"]; !ok {
		t.Fatal("no serve command")
	}
	err := runServe(testRegistry(t), t.TempDir(), nil)
	if err == nil || !strings.Contains(err.Error(), "usage: lai serve <model> [--engine E] [--ctx N] [--port N] [-- engine args]") {
		t.Errorf("%v", err)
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

func TestSetupTodoPerMachine(t *testing.T) {
	reg, _ := registryWithFiles(t)
	if got, want := reg.todoModels(true, "llamacpp"), []string{"cyber", "uncensored", "qwen-image"}; !reflect.DeepEqual(got, want) {
		t.Errorf("mac todo %v, want %v (no qwen4, no PC pictures, no uncensored-gsq)", got, want)
	}
	if got, want := reg.todoModels(false, "strata"), []string{"cyber", "qwen4", "uncensored-gsq", "klein", "zimage"}; !reflect.DeepEqual(got, want) {
		t.Errorf("pc todo %v, want %v (no uncensored, no qwen-image)", got, want)
	}
	// cyber's drafter lives in the uncensored dir: the PC (strata, no drafter) is complete without it, the Mac is not
	reg, _ = registryWithFiles(t, cyberShard1, cyberShard2)
	if got := reg.todoModels(false, "strata"); contains(got, "cyber") {
		t.Errorf("cyber is complete on the pc: %v", got)
	}
	if got := reg.todoModels(true, "llamacpp"); !contains(got, "cyber") {
		t.Errorf("cyber still needs its drafter on the mac: %v", got)
	}
	// and the Mac's own files do not make the PC's missing build look done
	if got := reg.todoModels(false, "strata"); !contains(got, "uncensored-gsq") {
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

func TestLaiModelsEndpoint(t *testing.T) {
	reg, _ := registryWithFiles(t, cyberShard1, cyberShard2)
	eng := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer eng.Close()
	target, _ := url.Parse(eng.URL)
	m, _ := newTestManager(&fakeStarter{})
	srv := httptest.NewServer(newServer(m, reg, Host{Engine: "strata", GPU: "cuda", IdleMinutes: 20}, target).Handler())
	defer srv.Close()
	get := func() map[string]ModelInfo {
		got, note := fetchPCModels(srv.URL)
		if note != "" {
			t.Fatal(note)
		}
		return got
	}
	got := get()
	if mi := got["cyber"]; !mi.Downloaded || mi.Loaded || mi.Engine != "strata" || mi.Kind != "chat" {
		t.Errorf("cyber %+v", mi)
	}
	if mi := got["qwen4"]; mi.Downloaded {
		t.Errorf("qwen4 %+v", mi)
	}
	if _, ok := got["uncensored"]; ok {
		t.Error("uncensored has no PC settings of its own: the client maps it to uncensored-gsq")
	}
	if mi, ok := got["klein"]; !ok || mi.Kind != "image" || mi.Downloaded {
		t.Errorf("klein %+v", mi)
	}
	if _, ok := got["qwen-image"]; ok {
		t.Error("the Mac's picture model is not the server's")
	}
	if err := m.Load("cyber", "strata"); err != nil {
		t.Fatal(err)
	}
	if !get()["cyber"].Loaded || get()["qwen4"].Loaded {
		t.Errorf("loaded flags %+v", get())
	}
}

func TestModelsTablePcOnAndOff(t *testing.T) {
	reg, _ := registryWithFiles(t, cyberShard1, cyberShard2)
	host := Host{Engine: "llamacpp", Server: "http://x"}
	pc := map[string]ModelInfo{
		"qwen4": {Key: "qwen4", Downloaded: true, Loaded: true}, "cyber": {Key: "cyber", Downloaded: true},
		"uncensored-gsq": {Key: "uncensored-gsq", Downloaded: true}, "klein": {Key: "klein", Downloaded: true}, "zimage": {Key: "zimage"},
	}
	var b bytes.Buffer
	printModels(&b, reg, host, true, pc, "", true)
	rows := map[string][]string{}
	for _, l := range strings.Split(strings.TrimSpace(b.String()), "\n")[1:] {
		rows[strings.Fields(l)[0]] = strings.Split(regexpSpaces.ReplaceAllString(l, "|"), "|")
	}
	for k, want := range map[string]string{
		"qwen4":      "qwen4|chat|pc|-|ready (loaded)|pc/qwen4 (+images)",
		"cyber":      "cyber|chat|mac, pc|partial (2/3 files)|downloaded|local/qwen4-cyber, pc/qwen4-cyber",
		"uncensored": "uncensored|chat|mac, pc|not downloaded|downloaded|local/qwen4-uncensored, pc/qwen4-uncensored",
		"qwen-image": "qwen-image|image|mac|not downloaded|-|lai img --local",
		"klein":      "klein|image|pc|-|downloaded|lai img (default on pc)",
		"zimage":     "zimage|image|pc|-|not downloaded|lai img --model zimage",
	} {
		if got := strings.Join(rows[k], "|"); got != want {
			t.Errorf("%s:\n got %s\nwant %s", k, got, want)
		}
	}
	if _, ok := rows["uncensored-gsq"]; ok || strings.Contains(b.String(), "pc:") {
		t.Errorf("the gsq build is listed under uncensored, no note when the pc answers:\n%s", b.String())
	}
	// PC off: the rest still prints, with the note
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	got, note := fetchPCModels(dead.URL)
	b.Reset()
	printModels(&b, reg, host, true, got, note, true)
	if note != "pc: offline" || !strings.HasSuffix(b.String(), "pc: offline\n") || !strings.Contains(b.String(), "downloaded") {
		t.Errorf("offline:\n%s", b.String())
	}
	// no server in host.toml: the PC column is "-" and there is no note
	b.Reset()
	printModels(&b, reg, Host{}, false, nil, "", true)
	if strings.Contains(b.String(), "?") || strings.Contains(b.String(), "pc:") {
		t.Errorf("no server:\n%s", b.String())
	}
}

func TestOpencodeUncensoredIsPcQwen4Uncensored(t *testing.T) {
	reg := testRegistry(t)
	p := filepath.Join(t.TempDir(), "opencode.json")
	os.WriteFile(p, []byte(`{"provider":{"pc":{"npm":"x","options":{"baseURL":"http://sdnspc:15240/v1","timeout":1},"models":{"qwen4-uncensored-gsq":{"name":"old"}}}}}`), 0o644)
	added, err := mergeOpencode(reg, p, "http://sdnspc:15240", true)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(added, "pc/qwen4-uncensored") || contains(added, "pc/qwen4-uncensored-gsq") {
		t.Errorf("added %v", added)
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(b2s(b), `"name": "old"`) || !strings.Contains(b2s(b), `"qwen4-uncensored":`) {
		t.Errorf("%s", b)
	}
	// both ids load the GSQ build on the server
	for _, id := range []string{"qwen4-uncensored", "qwen4-uncensored-gsq"} {
		if k, ok := resolveModel(reg, id); !ok || k != "uncensored-gsq" {
			t.Errorf("%s -> %s", id, k)
		}
	}
}

func b2s(b []byte) string { return string(b) }

func TestRegistryRefusesBadPcField(t *testing.T) {
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, ".config", "lai"), 0o755)
	os.WriteFile(filepath.Join(home, ".config", "lai", "models.toml"), []byte("[chat.a]\npc = \"nope\"\n"), 0o644)
	if _, err := LoadRegistry(home); err == nil || !strings.Contains(err.Error(), "pc = ") {
		t.Errorf("%v", err)
	}
}

var regexpSpaces = regexp.MustCompile(`\s{2,}`)
