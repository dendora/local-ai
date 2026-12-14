package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const healthTimeout = 10 * time.Minute

// engineProc is an engine started by lai server: a child process, or for Strata a server its launcher left behind.
type engineProc struct {
	cmd  *exec.Cmd
	eng  Engine
	done chan struct{} // closed when the child exits; nil for Strata
	home string
}

func (p *engineProc) Done() <-chan struct{} {
	if p.done == nil {
		return nil
	}
	return p.done
}

func (p *engineProc) Stop() error {
	if p.eng.Name() == "strata" {
		os.Remove(statePath(p.home))
		return p.eng.Stop()
	}
	return killTree(p.cmd, p.done)
}

// waitHealthy polls base/health until it answers 200, the child exits (done closes) or the timeout passes.
func waitHealthy(base string, timeout, every time.Duration, done <-chan struct{}) error {
	return waitURL("engine", base+"/health", timeout, every, done)
}

// waitURL polls url (what: the name for errors) until it answers 200, the child exits (done closes) or the timeout passes.
func waitURL(what, url string, timeout, every time.Duration, done <-chan struct{}) error {
	deadline := time.Now().Add(timeout)
	c := http.Client{Timeout: 3 * time.Second}
	for {
		if resp, err := c.Get(url); err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s not healthy after %s", what, timeout)
		}
		select {
		case <-done:
			return fmt.Errorf("%s exited while starting", what)
		case <-time.After(every):
		}
	}
}

// startReal starts a registry model as a child of lai server, on 127.0.0.1:portEngine.
func startReal(reg *Registry, host Host, home string, env Env) startFunc {
	return func(key, engine string) (proc, error) {
		run, err := reg.serverRun(key, engine, host.GPU)
		if err != nil {
			return nil, err
		}
		for _, p := range run.files() {
			if _, err := os.Stat(p); err != nil {
				return nil, fmt.Errorf("missing %s: run lai pull %s", p, key)
			}
		}
		if err := env.checkChat(portEngine); err != nil {
			return nil, err
		}
		eng, err := engineByName(engine)
		if err != nil {
			return nil, err
		}
		if err := eng.Available(); err != nil {
			return nil, err
		}
		cmd, err := eng.Start(run, Opts{Ctx: run.Chat.Ctx, Port: portEngine, GPU: host.GPU})
		if err != nil {
			return nil, err
		}
		logf := filepath.Join(home, ".cache", "lai", "server.log")
		os.MkdirAll(filepath.Dir(logf), 0o755)
		if f, err := os.OpenFile(logf, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
			defer f.Close()
			cmd.Stdout, cmd.Stderr = f, f
		}
		cmd.Stdin = nil
		p := &engineProc{cmd: cmd, eng: eng, home: home}
		if engine == "strata" { // the launcher returns once the server is up
			if err := writeState(home, chatState{"strata", key}); err != nil {
				return nil, err
			}
			if err := cmd.Run(); err != nil {
				os.Remove(statePath(home))
				return nil, fmt.Errorf("strata launch: %w", err)
			}
		} else {
			if err := cmd.Start(); err != nil {
				return nil, err
			}
			p.done = make(chan struct{})
			go func() { cmd.Wait(); close(p.done) }()
		}
		if err := waitHealthy(engineBase(), healthTimeout, time.Second, p.Done()); err != nil {
			p.Stop()
			return nil, err
		}
		return p, nil
	}
}

func engineBase() string { return fmt.Sprintf("http://127.0.0.1:%d", portEngine) }

// parseTailscaleIP takes the first IPv4 address from `tailscale ip -4` output.
func parseTailscaleIP(out string) (string, error) {
	for _, l := range strings.Fields(out) {
		if ip := net.ParseIP(l); ip != nil && ip.To4() != nil {
			return l, nil
		}
	}
	return "", errors.New("no tailscale IPv4 address")
}

// tailscaleBin is the tailscale CLI: on PATH, else where each OS's installer puts it.
func tailscaleBin() (string, error) {
	if p, err := exec.LookPath("tailscale"); err == nil {
		return p, nil
	}
	for _, p := range []string{`C:\Program Files\Tailscale\tailscale.exe`, "/Applications/Tailscale.app/Contents/MacOS/Tailscale"} {
		if exists(p) {
			return p, nil
		}
	}
	return "", errors.New("tailscale not found")
}

func tailscaleIP() (string, error) {
	bin, err := tailscaleBin()
	if err != nil {
		return "", err
	}
	out, err := exec.Command(bin, "ip", "-4").Output()
	if err != nil {
		return "", fmt.Errorf("tailscale ip -4: %w (is Tailscale running?)", err)
	}
	return parseTailscaleIP(string(out))
}

// listenAddr turns --listen into an address: "" is this machine only (127.0.0.1), "tailscale" the tailnet IPv4,
// anything else an address as given (a bare host or IP gets the default port).
func listenAddr(v string, tailnet func() (string, error)) (string, error) {
	port := fmt.Sprint(portChat)
	switch v {
	case "":
		return net.JoinHostPort("127.0.0.1", port), nil
	case "tailscale":
		ip, err := tailnet()
		if err != nil {
			return "", fmt.Errorf("--listen tailscale needs the tailnet address: %w", err)
		}
		return net.JoinHostPort(ip, port), nil
	}
	if _, p, err := net.SplitHostPort(v); err == nil {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("--listen %q: bad port", v)
		}
		return v, nil
	}
	if bare := strings.Trim(v, "[]"); bare != "" && (net.ParseIP(bare) != nil || !strings.Contains(bare, ":")) {
		return net.JoinHostPort(bare, port), nil
	}
	return "", fmt.Errorf("--listen %q: use tailscale, an address like 0.0.0.0:%s, or a host name", v, port)
}

// runServer is `lai server`: the daemon. It listens on 127.0.0.1 unless --listen says otherwise. There is no API
// key: exposing the port (a tailnet, a trusted LAN) is the owner's decision.
func runServer(reg *Registry, home string, args []string) error {
	fs := flag.NewFlagSet("server", flag.ContinueOnError)
	listen := fs.String("listen", "", "address to listen on: tailscale (this machine's tailnet IPv4), an address like 0.0.0.0:"+fmt.Sprint(portChat)+" (default: 127.0.0.1:"+fmt.Sprint(portChat)+")")
	if err := fs.Parse(args); err != nil {
		return err
	}
	host, err := LoadHost(home)
	if err != nil {
		return err
	}
	if *listen == "" {
		*listen = host.Listen // host.toml: listen = "tailscale" changes an autostarted server without touching its task
	}
	stdin, _ := os.Stdin.Stat()
	checkWiredAtStart(realEnv().WiredMB, os.Stdin, os.Stdout, stdin != nil && stdin.Mode()&os.ModeCharDevice != 0, func(a ...string) error {
		c := exec.Command(a[0], a[1:]...)
		c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
		return c.Run()
	})
	addr, err := listenAddr(*listen, tailscaleIP)
	if err != nil {
		return err
	}
	wait := time.Duration(0)
	if os.Getenv(restartEnv) == "1" {
		wait = 30 * time.Second // started by an update: the old server may still be closing the port
	}
	ln, err := listenRetry(addr, wait, 250*time.Millisecond)
	if err != nil {
		return err
	}
	// A server stopped hard (schtasks /end on an update, kill -9) leaves its engine and ComfyUI running and holding
	// the GPU; this one starts from a free card.
	for _, port := range []int{portEngine, portImage} {
		if what := freeStalePort(port); what != "" {
			fmt.Printf("lai server: ended %s left on :%d by an earlier run\n", what, port)
		}
	}
	target, _ := url.Parse(engineBase())
	env := realEnv()
	m := newManager(realClock{}, startReal(reg, host, home, env), host.Engine, time.Duration(host.IdleMinutes)*time.Minute)
	m.awake = keepAwake
	m.probe = probeURL(engineBase() + "/health")
	if s := (&Server{Reg: reg, Host: host}); len(s.imageModels()) > 0 {
		m.startImg = startComfy(home, reg, host.GPU)
		m.probeImg = probeURL(comfyBase() + "/system_stats")
	}
	if env.UsedVRAMMB != nil {
		m.gpuFree = func() error { return waitGPUFree(env.UsedVRAMMB, gpuFreeMaxMB, gpuFreeTimeout, time.Second) }
	}
	s := newServer(m, reg, host, target)
	s.Extra = func(st *Status) {
		if env.FreeVRAMMB != nil {
			if mb, err := env.FreeVRAMMB(); err == nil {
				st.FreeVRAMMB = &mb
			}
		}
		st.FreeMemory = freeMemory()
	}
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second}
	var restarting atomic.Bool // set before an update closes the server: restartServer ends the process, not main
	if u, err := newUpdater(); err == nil {
		s.Updater = u
		s.Restart = func() {
			restarting.Store(true)
			restartServer(m, srv, u.exe)
		}
	}
	srv.Handler = s.Handler()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				m.Tick()
			}
		}
	}()
	go func() {
		<-ctx.Done()
		m.Unload()
		srv.Close()
	}()
	fmt.Printf("lai server on http://%s: %s, %s (idle unload after %d min)\n", ln.Addr(), host.Engine, host.GPU, host.IdleMinutes)
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	if restarting.Load() {
		select {} // restartServer spawns the new binary (or exits 75) and calls os.Exit
	}
	return nil
}
