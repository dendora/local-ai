package main

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type fakeProc struct {
	stopped atomic.Bool
	done    chan struct{}
}

func (p *fakeProc) Stop() error {
	if p.stopped.CompareAndSwap(false, true) && p.done != nil {
		close(p.done)
	}
	return nil
}
func (p *fakeProc) Done() <-chan struct{} { return p.done }

// fakeStarter counts starts and engines alive at once (must never exceed 1).
type fakeStarter struct {
	starts, alive, maxAlive atomic.Int32
	gate                    chan struct{} // when set, start blocks until it is closed
	procs                   []*fakeProc
	mu                      sync.Mutex
}

func (f *fakeStarter) start(key, engine string) (proc, error) {
	f.starts.Add(1)
	n := f.alive.Add(1)
	for {
		m := f.maxAlive.Load()
		if n <= m || f.maxAlive.CompareAndSwap(m, n) {
			break
		}
	}
	if f.gate != nil {
		<-f.gate
	}
	p := &fakeProc{done: make(chan struct{})}
	f.mu.Lock()
	f.procs = append(f.procs, p)
	f.mu.Unlock()
	return &countingProc{fakeProc: p, f: f}, nil
}

type countingProc struct {
	*fakeProc
	f *fakeStarter
}

func (c *countingProc) Stop() error {
	if !c.stopped.Load() {
		c.f.alive.Add(-1)
	}
	return c.fakeProc.Stop()
}

func newTestManager(f *fakeStarter) (*Manager, *fakeClock) {
	clk := &fakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	return newManager(clk, f.start, "strata", 20*time.Minute), clk
}

func TestResolveModel(t *testing.T) {
	reg := testRegistry(t)
	for _, c := range []struct{ in, engine, want string }{
		{"qwen4", "strata", "qwen4"}, {"cyber", "strata", "cyber"}, {"qwen4-cyber", "strata", "cyber"},
		// one name per model: the server resolves it to the build its engine runs
		{"qwen4-uncensored", "strata", "uncensored-gsq"}, {"uncensored", "strata", "uncensored-gsq"},
		{"uncensored-gsq", "strata", "uncensored-gsq"}, {"qwen4-uncensored-gsq", "strata", "uncensored-gsq"},
		{"uncensored", "llamacpp", "uncensored"}, {"qwen4-uncensored", "llamacpp", "uncensored"}, {"uncensored", "betelgeuse", "uncensored"},
	} {
		if got, ok := resolveModel(reg, c.in, c.engine); !ok || got != c.want {
			t.Errorf("%s on %s -> %q %v, want %q", c.in, c.engine, got, ok, c.want)
		}
	}
	for _, in := range []string{"gpt-4", "", "qwen-image"} {
		if _, ok := resolveModel(reg, in, "strata"); ok {
			t.Errorf("%q must not resolve", in)
		}
	}
}

// What a server runs is decided by its engine and GPU, not by a machine kind.
func TestServerRunPerEngineAndGPU(t *testing.T) {
	reg := testRegistry(t)
	if run, err := reg.serverRun("uncensored", "strata", "cuda"); err != nil || run.Key != "uncensored-gsq" || run.Engine != "strata" {
		t.Errorf("%+v %v", run, err)
	}
	if run, err := reg.serverRun("uncensored", "llamacpp", "metal"); err != nil || run.Key != "uncensored" {
		t.Errorf("%+v %v", run, err)
	}
	if _, err := reg.serverRun("qwen4", "llamacpp", "metal"); err == nil || !strings.Contains(err.Error(), "needs a cuda GPU") {
		t.Errorf("qwen4 on a Mac server: %v", err)
	}
	if _, err := reg.serverRun("qwen4", "llamacpp", "cuda"); err != nil {
		t.Errorf("qwen4 on llamacpp + cuda: %v", err)
	}
	if _, err := reg.serverRun("nope", "llamacpp", "metal"); err == nil || !strings.Contains(err.Error(), "unknown chat model") {
		t.Errorf("%v", err)
	}
	// the old spellings still load: pc = "key" is a variant for every non-llamacpp engine, pc_only a cuda need
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, ".config", "lai"), 0o755)
	os.WriteFile(filepath.Join(home, ".config", "lai", "models.toml"),
		[]byte("[chat.a]\npc = \"b\"\npc_only = true\n[chat.b]\n[chat.b.engines.strata]\nfamily = \"f\"\n"), 0o644)
	r, err := LoadRegistry(home)
	if err != nil || r.variantKey("a", "strata") != "b" || r.variantKey("a", "llamacpp") != "a" || r.Chat["a"].NeedsGPU != "cuda" {
		t.Errorf("legacy fields: %v %+v", err, r.Chat["a"])
	}
}

func TestConcurrentLoadsStartOnce(t *testing.T) {
	f := &fakeStarter{gate: make(chan struct{})}
	m, _ := newTestManager(f)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- m.Load("qwen4", "") }()
	}
	for f.starts.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if st := m.Status().State; st != stLoading {
		t.Errorf("state %s, want loading", st)
	}
	close(f.gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if f.starts.Load() != 1 {
		t.Errorf("%d starts, want 1", f.starts.Load())
	}
	if st := m.Status(); st.State != stReady || st.Model != "qwen4" || st.Engine != "strata" {
		t.Errorf("status %+v", st)
	}
}

func TestSwapBlockedWhileInFlightThenAllowed(t *testing.T) {
	f := &fakeStarter{}
	m, _ := newTestManager(f)
	done, err := m.Acquire("qwen4")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Acquire("cyber"); err == nil || err.Error() != "busy with qwen4" {
		t.Fatalf("want busy, got %v", err)
	}
	if err := m.Load("cyber", "llamacpp"); err == nil {
		t.Fatal("explicit swap must be blocked too")
	}
	if m.Status().Model != "qwen4" || f.starts.Load() != 1 {
		t.Fatal("blocked swap changed state")
	}
	done()
	if _, err := m.Acquire("cyber"); err != nil {
		t.Fatal(err)
	}
	if st := m.Status(); st.Model != "cyber" || f.starts.Load() != 2 || f.maxAlive.Load() != 1 {
		t.Errorf("status %+v starts %d maxAlive %d", st, f.starts.Load(), f.maxAlive.Load())
	}
}

func TestUnloadFreesAndNoModelIs503(t *testing.T) {
	f := &fakeStarter{}
	m, _ := newTestManager(f)
	if _, err := m.Acquire(""); err != errNoModel {
		t.Fatalf("idle, no model: %v", err)
	}
	if err := m.Load("qwen4", ""); err != nil {
		t.Fatal(err)
	}
	if rel, err := m.Acquire(""); err != nil { // no model named: whatever runs
		t.Fatal(err)
	} else {
		rel()
	}
	if err := m.Unload(); err != nil {
		t.Fatal(err)
	}
	if f.alive.Load() != 0 || m.Status().State != stIdle {
		t.Errorf("alive %d state %s", f.alive.Load(), m.Status().State)
	}
	if err := m.Unload(); err != nil { // idempotent
		t.Fatal(err)
	}
}

func TestIdleUnloadWithFakeClockAndLongRequest(t *testing.T) {
	f := &fakeStarter{}
	m, clk := newTestManager(f)
	if err := m.Load("qwen4", ""); err != nil {
		t.Fatal(err)
	}
	clk.Add(19 * time.Minute)
	m.Tick()
	if m.Status().State != stReady {
		t.Fatal("unloaded too early")
	}
	// a long request opens at minute 19 and runs 60 minutes: activity, never idle
	done, _ := m.Acquire("qwen4")
	clk.Add(60 * time.Minute)
	m.Tick()
	if m.Status().State != stReady {
		t.Fatal("unloaded with a request open")
	}
	done() // ends: the idle clock restarts from now
	clk.Add(19 * time.Minute)
	m.Tick()
	if m.Status().State != stReady {
		t.Fatal("idle clock did not restart at the end of the request")
	}
	clk.Add(2 * time.Minute)
	m.Tick()
	if st := m.Status(); st.State != stIdle || f.alive.Load() != 0 {
		t.Errorf("not unloaded after idle: %+v", st)
	}
}

func TestEngineCrashShowsAndNextLoadStartsClean(t *testing.T) {
	f := &fakeStarter{}
	m, _ := newTestManager(f)
	m.Load("qwen4", "")
	f.procs[0].Stop() // dies on its own
	for i := 0; i < 200 && m.Status().State != stIdle; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if st := m.Status(); st.State != stIdle || st.Error == "" {
		t.Fatalf("status %+v", st)
	}
	if _, err := m.Acquire(""); err != errNoModel {
		t.Errorf("after crash: %v", err)
	}
	if err := m.Load("qwen4", ""); err != nil || m.Status().Error != "" {
		t.Errorf("clean restart: %v %+v", err, m.Status())
	}
}

func newTestServer(t *testing.T, engine http.Handler) (*httptest.Server, *fakeStarter, *Manager) {
	t.Helper()
	eng := httptest.NewServer(engine)
	t.Cleanup(eng.Close)
	target, _ := url.Parse(eng.URL)
	f := &fakeStarter{}
	m, _ := newTestManager(f)
	s := newServer(m, testRegistry(t), Host{Engine: "strata", GPU: "cuda", IdleMinutes: 20}, target)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv, f, m
}

func TestProxyStreamsAndAutoLoads(t *testing.T) {
	release := make(chan struct{})
	srv, f, m := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: one\n\n")
		w.(http.Flusher).Flush()
		<-release // the client must see "one" before the engine finishes
		fmt.Fprint(w, "data: two\n\n")
	}))
	resp, err := http.Post(srv.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"qwen4","stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	rd := bufio.NewReader(resp.Body)
	line, err := rd.ReadString('\n')
	if err != nil || line != "data: one\n" {
		t.Fatalf("first chunk %q %v", line, err)
	}
	if m.Status().InFlight != 1 {
		t.Errorf("in flight %d", m.Status().InFlight)
	}
	close(release)
	rest, _ := io.ReadAll(rd)
	if !strings.Contains(string(rest), "data: two") {
		t.Errorf("rest %q", rest)
	}
	if f.starts.Load() != 1 || m.Status().Model != "qwen4" {
		t.Errorf("auto-load: starts %d %+v", f.starts.Load(), m.Status())
	}
}

func TestProxyErrorCases(t *testing.T) {
	srv, _, m := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "{}") }))
	post := func(path, body string) (int, string) {
		resp, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := post("/v1/chat/completions", `{"messages":[]}`); code != 503 || !strings.Contains(body, "no model loaded") {
		t.Errorf("no model: %d %s", code, body)
	}
	if code, _ := post("/v1/chat/completions", `{"model":"gpt-4"}`); code != 404 {
		t.Errorf("unknown model: %d", code)
	}
	if code, _ := post("/v1/chat/completions", `{"model":"qwen4"}`); code != 200 {
		t.Errorf("auto-load: %d", code)
	}
	if code, _ := post("/v1/chat/completions", `{"messages":[]}`); code != 200 {
		t.Errorf("no model, one loaded: %d", code)
	}
	// busy: hold a request open, ask for another model
	done, _ := m.Acquire("qwen4")
	if code, body := post("/v1/chat/completions", `{"model":"qwen4-cyber"}`); code != 409 || !strings.Contains(body, "busy with qwen4") {
		t.Errorf("busy: %d %s", code, body)
	}
	done()
}

func TestControlAPI(t *testing.T) {
	srv, f, _ := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	c := &http.Client{}
	var st Status
	if err := call(c, "POST", srv.URL+"/lai/load", map[string]string{"model": "qwen4"}, &st); err != nil || st.State != stReady || st.Engine != "strata" {
		t.Fatalf("load: %v %+v", err, st)
	}
	if err := call(c, "POST", srv.URL+"/lai/load", map[string]string{"model": "nope"}, nil); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("unknown: %v", err)
	}
	if err := call(c, "POST", srv.URL+"/lai/load", map[string]string{"model": "uncensored-gsq", "engine": "llamacpp"}, nil); err == nil || !strings.Contains(err.Error(), "no settings for engine \"llamacpp\"") {
		t.Errorf("gsq on llamacpp: %v", err)
	}
	if err := call(c, "GET", srv.URL+"/lai/status", nil, &st); err != nil || st.Model != "qwen4" {
		t.Errorf("status: %v %+v", err, st)
	}
	// one name per model: uncensored, its OpenCode id and the old gsq names all load the GSQ build
	for _, name := range []string{"uncensored", "qwen4-uncensored", "uncensored-gsq", "qwen4-uncensored-gsq"} {
		if err := call(c, "POST", srv.URL+"/lai/load", map[string]string{"model": name}, &st); err != nil || st.Model != "uncensored-gsq" || st.Engine != "strata" {
			t.Errorf("load %s: %v %+v", name, err, st)
		}
	}
	if err := call(c, "POST", srv.URL+"/lai/unload", nil, &st); err != nil || st.State != stIdle || f.alive.Load() != 0 {
		t.Errorf("unload: %v %+v", err, st)
	}
}

func TestWaitHealthyAndTailscaleIP(t *testing.T) {
	var n atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) < 3 {
			w.WriteHeader(503)
		}
	}))
	defer h.Close()
	if err := waitHealthy(h.URL, 5*time.Second, 5*time.Millisecond, nil); err != nil || n.Load() != 3 {
		t.Errorf("err %v after %d", err, n.Load())
	}
	exited := make(chan struct{})
	close(exited)
	if err := waitHealthy("http://127.0.0.1:1", 5*time.Second, time.Millisecond, exited); err == nil {
		t.Error("exited engine must fail fast")
	}
	if ip, err := parseTailscaleIP("100.101.102.103\n"); err != nil || ip != "100.101.102.103" {
		t.Errorf("%q %v", ip, err)
	}
	if _, err := parseTailscaleIP(""); err == nil {
		t.Error("empty must fail")
	}
}

// Strata refuses requests whose Host is not its own address; the proxy must send the engine's host.
func TestProxySendsEngineHost(t *testing.T) {
	var got string
	eng := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Host
		w.Write([]byte(`{}`))
	}))
	defer eng.Close()
	target, _ := url.Parse(eng.URL)
	m := newManager(realClock{}, func(key, engine string) (proc, error) { return &fakeProc{done: make(chan struct{})}, nil }, "strata", time.Hour)
	if err := m.Load("qwen4", ""); err != nil {
		t.Fatal(err)
	}
	s := newServer(m, testRegistry(t), Host{Engine: "strata", GPU: "cuda", IdleMinutes: 20}, target)
	req := httptest.NewRequest("POST", "http://gpu-box:15240/v1/chat/completions", strings.NewReader(`{"model":"qwen4"}`))
	s.Handler().ServeHTTP(httptest.NewRecorder(), req)
	if got != target.Host {
		t.Errorf("engine saw Host %q, want %q", got, target.Host)
	}
}
