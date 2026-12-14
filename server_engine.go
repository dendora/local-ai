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
	"strings"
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
func startReal(reg *Registry, host Host, home string) startFunc {
	return func(key, engine string) (proc, error) {
		run, err := reg.Run(key, engine)
		if err != nil {
			return nil, err
		}
		for _, p := range run.files() {
			if _, err := os.Stat(p); err != nil {
				return nil, fmt.Errorf("missing %s: run lai pull %s", p, key)
			}
		}
		if err := realEnv().checkChat(portEngine); err != nil {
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

func tailscaleIP() (string, error) {
	bin := "tailscale"
	if _, err := exec.LookPath(bin); err != nil {
		bin = `C:\Program Files\Tailscale\tailscale.exe`
	}
	out, err := exec.Command(bin, "ip", "-4").Output()
	if err != nil {
		return "", fmt.Errorf("tailscale ip -4: %w (is Tailscale running?)", err)
	}
	return parseTailscaleIP(string(out))
}

// runServer is `lai server`: the thin server on the tailnet address.
func runServer(reg *Registry, home string, args []string) error {
	fs := flag.NewFlagSet("server", flag.ContinueOnError)
	listen := fs.String("listen", "", "address to listen on (default: tailscale IPv4 :"+fmt.Sprint(portChat)+")")
	if err := fs.Parse(args); err != nil {
		return err
	}
	host, err := LoadHost(home)
	if err != nil {
		return err
	}
	addr := *listen
	if addr == "" {
		ip, err := tailscaleIP()
		if err != nil {
			return fmt.Errorf("refusing to start without the tailnet address: %w", err)
		}
		addr = net.JoinHostPort(ip, fmt.Sprint(portChat))
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	// A server stopped hard (schtasks /end on an update) leaves its engine and ComfyUI running and holding
	// the GPU; this one starts from a free card.
	for _, port := range []int{portEngine, portImage} {
		if what := freeStalePort(port); what != "" {
			fmt.Printf("lai server: ended %s left on :%d by an earlier run\n", what, port)
		}
	}
	target, _ := url.Parse(engineBase())
	m := newManager(realClock{}, startReal(reg, host, home), host.Engine, time.Duration(host.IdleMinutes)*time.Minute)
	m.awake = keepAwake
	m.probe = probeURL(engineBase() + "/health")
	env := realEnv()
	if _, ok := reg.Image[defaultImageModel]; ok {
		m.startImg = startComfy(home)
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
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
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
	fmt.Printf("lai server on http://%s (idle unload after %d min)\n", ln.Addr(), host.IdleMinutes)
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
