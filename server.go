package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
	"time"
)

// States of the one engine slot lai server manages.
const (
	stIdle     = "idle"
	stLoading  = "loading"
	stReady    = "ready"
	stStopping = "stopping"
)

// Kinds of work the one GPU slot holds: a chat engine, or ComfyUI making pictures.
const (
	kindChat  = "chat"
	kindImage = "image"
)

// imageKey is the slot's key while ComfyUI runs (busy errors read "busy with image").
const imageKey = "image"

// proc is a running engine: Stop frees the GPU, Done closes when it exits on its own (nil: unknown).
type proc interface {
	Stop() error
	Done() <-chan struct{}
}

// startFunc starts engine for model key and returns once it is healthy.
type startFunc func(key, engine string) (proc, error)

type clock interface{ Now() time.Time }

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

var errNoImage = errors.New("pictures are not set up on this server: lai setup --image")

var errNoModel = errors.New("no model loaded: lai load <model>")

type busyError struct{ model string }

func (e busyError) Error() string { return "busy with " + e.model }

// op is one load/swap/unload in progress; waiters block on done.
type op struct {
	done chan struct{}
	key  string
	err  error
}

// Manager is the state machine: at most one engine, ever. All fields are guarded by mu.
type Manager struct {
	clk       clock
	start     startFunc
	awake     func() func()        // keeps the machine awake while loaded; returns the release (nil: none)
	probe     func() bool          // engine still healthy (nil: skip)
	startImg  func() (proc, error) // starts ComfyUI (nil: pictures are not available)
	probeImg  func() bool          // ComfyUI still healthy (nil: skip)
	gpuFree   func() error         // waits until the GPU is free after one kind stopped for the other (nil: skip)
	idle      time.Duration
	defEngine string

	mu       sync.Mutex
	state    string
	kind     string // kindChat or kindImage while something runs or loads
	key      string
	engine   string
	since    time.Time
	last     time.Time // last request start or end
	inflight int
	cur      proc
	release  func()
	op       *op
	lastErr  string
}

func newManager(clk clock, start startFunc, defEngine string, idle time.Duration) *Manager {
	return &Manager{clk: clk, start: start, defEngine: defEngine, idle: idle, state: stIdle}
}

// Status is the JSON of GET /lai/status.
type Status struct {
	State       string     `json:"state"`
	Kind        string     `json:"kind,omitempty"` // chat or image: what holds the GPU
	Model       string     `json:"model,omitempty"`
	Engine      string     `json:"engine,omitempty"`
	Since       *time.Time `json:"since,omitempty"`
	LastRequest *time.Time `json:"last_request,omitempty"`
	InFlight    int        `json:"in_flight"`
	IdleMinutes int        `json:"idle_minutes"`
	Error       string     `json:"error,omitempty"`
	FreeVRAMMB  *int       `json:"free_vram_mb,omitempty"`
	FreeMemory  string     `json:"free_memory,omitempty"`
	Version     string     `json:"version,omitempty"` // the server's lai version
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := Status{State: m.state, Kind: m.kind, Model: m.key, Engine: m.engine, InFlight: m.inflight,
		IdleMinutes: int(m.idle / time.Minute), Error: m.lastErr}
	if m.state == stReady {
		since, last := m.since, m.last
		s.Since, s.LastRequest = &since, &last
	}
	return s
}

// Busy says whether a load, a request or a picture is in progress (an update must wait).
func (m *Manager) Busy() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.op != nil || m.state == stLoading || m.inflight > 0
}

// Load makes key the running model on engine ("" = default) and returns when it is ready.
func (m *Manager) Load(key, engine string) error {
	rel, err := m.ensure(key, engine, false)
	if rel != nil {
		rel()
	}
	return err
}

// Acquire is a /v1 request starting: it loads key when needed ("" = whatever runs) and counts the
// request as in flight until the returned function is called.
func (m *Manager) Acquire(key string) (func(), error) { return m.ensure(key, "", true) }

func (m *Manager) ensure(key, engine string, acquire bool) (func(), error) {
	for {
		m.mu.Lock()
		if o := m.op; o != nil {
			m.mu.Unlock()
			<-o.done
			if o.err != nil && key != "" && o.key == key {
				return nil, o.err
			}
			continue
		}
		same := m.state == stReady && m.kind == kindChat && (key == "" || (key == m.key && (engine == "" || engine == m.engine)))
		switch {
		case same:
			return m.acquireLocked(acquire), nil
		case key == "":
			m.mu.Unlock()
			return nil, errNoModel
		case m.state == stReady && m.inflight > 0:
			model := m.key
			m.mu.Unlock()
			return nil, busyError{model}
		}
		if engine == "" {
			engine = m.defEngine
		}
		return m.transitionLocked(kindChat, key, engine, acquire)
	}
}

// AcquireImage is an image job starting: ComfyUI is started when needed (an idle chat engine is stopped
// first, the GPU must be free before it starts) and the job counts as in flight until the returned func is called.
// A chat request in flight means busy.
func (m *Manager) AcquireImage() (func(), error) {
	for {
		m.mu.Lock()
		if o := m.op; o != nil {
			m.mu.Unlock()
			<-o.done
			continue
		}
		switch {
		case m.state == stReady && m.kind == kindImage:
			return m.acquireLocked(true), nil
		case m.state == stReady && m.inflight > 0:
			model := m.key
			m.mu.Unlock()
			return nil, busyError{model}
		case m.startImg == nil:
			m.mu.Unlock()
			return nil, errNoImage
		}
		return m.transitionLocked(kindImage, imageKey, "", true)
	}
}

// acquireLocked ends the critical section; the returned func ends the request.
func (m *Manager) acquireLocked(acquire bool) func() {
	m.last = m.clk.Now()
	if !acquire {
		m.mu.Unlock()
		return func() {}
	}
	m.inflight++
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		m.inflight--
		m.last = m.clk.Now()
		m.mu.Unlock()
	}
}

// stopCurLocked stops the running engine with mu released; the caller owns m.op.
func (m *Manager) stopCurLocked() error {
	p, rel := m.cur, m.release
	m.cur, m.release = nil, nil
	m.state = stStopping
	m.mu.Unlock()
	err := p.Stop()
	if rel != nil {
		rel()
	}
	m.mu.Lock()
	m.state, m.kind, m.key, m.engine = stIdle, "", "", ""
	return err
}

// transitionLocked starts kind (a chat model key, or ComfyUI), first stopping what runs. When that was
// the other kind, it waits for the GPU to be free. Called with mu held and no op; returns with mu released.
func (m *Manager) transitionLocked(kind, key, engine string, acquire bool) (func(), error) {
	o := &op{done: make(chan struct{}), key: key}
	m.op = o
	var gpuErr error
	if m.cur != nil {
		other := m.kind != kind
		if err := m.stopCurLocked(); err != nil {
			m.lastErr = "stop: " + err.Error()
		}
		if other && m.gpuFree != nil {
			m.mu.Unlock()
			gpuErr = m.gpuFree()
			m.mu.Lock()
		}
	}
	m.state, m.kind, m.key, m.engine = stLoading, kind, key, engine
	m.mu.Unlock()
	var p proc
	err := gpuErr
	if err == nil && kind == kindImage {
		p, err = m.startImg()
	} else if err == nil {
		p, err = m.start(key, engine)
	}
	m.mu.Lock()
	m.op, o.err = nil, err
	defer close(o.done)
	if err != nil {
		m.state, m.kind, m.key, m.engine, m.lastErr = stIdle, "", "", "", err.Error()
		m.mu.Unlock()
		return nil, err
	}
	m.cur, m.state, m.since, m.lastErr = p, stReady, m.clk.Now(), ""
	if m.awake != nil {
		m.release = m.awake()
	}
	go m.watch(p)
	return m.acquireLocked(acquire), nil
}

// watch notices an engine that exits on its own.
func (m *Manager) watch(p proc) {
	d := p.Done()
	if d == nil {
		return
	}
	<-d
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cur == p && m.op == nil {
		m.crashedLocked("engine exited")
	}
}

func (m *Manager) crashedLocked(why string) {
	m.cur, m.state, m.kind, m.key, m.engine, m.lastErr = nil, stIdle, "", "", "", why
	if m.release != nil {
		m.release()
		m.release = nil
	}
}

// Unload stops the engine, also with requests in flight (an explicit decision). Idempotent.
func (m *Manager) Unload() error {
	for {
		m.mu.Lock()
		if o := m.op; o != nil {
			m.mu.Unlock()
			<-o.done
			continue
		}
		if m.cur == nil {
			m.mu.Unlock()
			return nil
		}
		return m.unloadLocked()
	}
}

// unloadLocked: mu held, no op, engine running. Returns with mu released.
func (m *Manager) unloadLocked() error {
	o := &op{done: make(chan struct{})}
	m.op = o
	err := m.stopCurLocked()
	m.op, o.err = nil, err
	m.mu.Unlock()
	close(o.done)
	return err
}

// Tick is the periodic housekeeping: idle unload (an open request counts as activity) and a health probe.
func (m *Manager) Tick() {
	m.mu.Lock()
	if m.op != nil || m.cur == nil || m.state != stReady {
		m.mu.Unlock()
		return
	}
	if m.inflight == 0 && m.clk.Now().Sub(m.last) >= m.idle {
		m.unloadLocked()
		return
	}
	p := m.probe
	if m.kind == kindImage {
		p = m.probeImg
	}
	m.mu.Unlock()
	if p != nil && !p() {
		m.mu.Lock()
		if m.op == nil && m.cur != nil {
			m.crashedLocked("engine stopped answering")
		}
		m.mu.Unlock()
	}
}

// --- HTTP

// Server is the control API plus the /v1 reverse proxy.
type Server struct {
	M     *Manager
	Reg   *Registry
	Host  Host
	Proxy *httputil.ReverseProxy
	Extra func(*Status) // adds free VRAM and memory
	// ComfyBase is the ComfyUI behind POST /lai/image (127.0.0.1 only); imgSem lets one image job through at a time.
	ComfyBase string
	imgSem    chan struct{}
	pullMu    sync.Mutex // one pull at a time
	// Updater replaces this server's binary (POST /lai/update; nil: not offered); Restart then ends this process
	// so the new binary serves (the real one never returns).
	Updater *updater
	Restart func()
}

func newServer(m *Manager, reg *Registry, host Host, engine *url.URL) *Server {
	// Rewrite + SetURL also sets the outbound Host to the engine's own address: Strata refuses other
	// host names (DNS-rebinding protection), and the engines only ever listen on 127.0.0.1.
	p := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) { pr.SetURL(engine) }}
	p.FlushInterval = -1 // stream tokens as they come
	p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "engine: " + err.Error()})
	}
	return &Server{M: m, Reg: reg, Host: host, Proxy: p, ComfyBase: comfyBase(), imgSem: make(chan struct{}, 1)}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /lai/load", s.handleLoad)
	mux.HandleFunc("POST /lai/unload", s.handleUnload)
	mux.HandleFunc("GET /lai/status", s.handleStatus)
	mux.HandleFunc("GET /lai/models", s.handleModels)
	mux.HandleFunc("POST /lai/image", s.handleImage)
	mux.HandleFunc("POST /lai/pull", s.handlePull)
	mux.HandleFunc("POST /lai/update", s.handleUpdate)
	mux.HandleFunc("GET /{$}", s.handlePage)
	mux.HandleFunc("/v1/", s.handleV1)
	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// resolveModel maps a model name from a request to the registry chat key a server running engine uses: the
// key itself or the OpenCode id, then the build that engine runs (uncensored -> uncensored-gsq on strata).
func resolveModel(reg *Registry, name, engine string) (string, bool) {
	key, ok := reg.canonical(name)
	if !ok {
		return "", false
	}
	return reg.variantKey(key, engine), true
}

func (s *Server) status() Status {
	st := s.M.Status()
	st.Version = laiVersion()
	if s.Extra != nil {
		s.Extra(&st)
	}
	return st
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.status()) }

func (s *Server) handleUnload(w http.ResponseWriter, r *http.Request) {
	if err := s.M.Unload(); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, s.status())
}

func (s *Server) handleLoad(w http.ResponseWriter, r *http.Request) {
	var req struct{ Model, Engine string }
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "bad JSON: " + err.Error()})
		return
	}
	engine := req.Engine
	if engine == "" {
		engine = s.Host.Engine
	}
	if _, err := engineByName(engine); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if _, ok := s.Reg.canonical(req.Model); !ok {
		writeJSON(w, 404, map[string]string{"error": fmt.Sprintf("unknown model %q (%s)", req.Model, joinKeys(s.Reg))})
		return
	}
	run, err := s.Reg.serverRun(req.Model, engine, s.Host.GPU)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if err := s.M.Load(run.Key, engine); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, s.status())
}

func joinKeys(reg *Registry) string {
	var b bytes.Buffer
	for i, k := range sortedKeys(reg.Chat) {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(k)
	}
	return b.String()
}

func writeError(w http.ResponseWriter, err error) {
	var busy busyError
	var ref refusal
	switch {
	case errors.As(err, &busy):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.As(err, &ref):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, errNoModel), errors.Is(err, errNoImage):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
}

// handleV1 proxies to the engine, loading the requested model first.
func (s *Server) handleV1(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<20))
	if err != nil {
		writeJSON(w, 413, map[string]string{"error": err.Error()})
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var req struct {
		Model string `json:"model"`
	}
	json.Unmarshal(body, &req) // no or odd body: no model, whatever runs serves it
	key := ""
	if req.Model != "" {
		var ok bool
		if key, ok = resolveModel(s.Reg, req.Model, s.Host.Engine); !ok {
			writeJSON(w, 404, map[string]string{"error": fmt.Sprintf("unknown model %q (%s)", req.Model, joinKeys(s.Reg))})
			return
		}
		if _, err := s.Reg.serverRun(req.Model, s.Host.Engine, s.Host.GPU); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	done, err := s.M.Acquire(key)
	if err != nil {
		writeError(w, err)
		return
	}
	defer done()
	s.Proxy.ServeHTTP(w, r)
}
