package main

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

const (
	portChat  = 8080
	portComfy = 8188
	portWeb   = 8189

	minWiredMB = 19000
	wiredLine  = "sudo sysctl iogpu.wired_limit_mb=19456"
)

// Env holds the system lookups the guards need; tests replace them.
type Env struct {
	PortOwner func(port int) string // "" when the port is free, else "name (pid N)"
	WiredMB   func() (int, error)
}

func realEnv() Env {
	return Env{PortOwner: portOwner, WiredMB: wiredLimitMB}
}

func portOwner(port int) string {
	cmd, pid := lsofOwner(port)
	if pid == 0 {
		return ""
	}
	return fmt.Sprintf("%s (pid %d)", cmd, pid)
}

func lsofOwner(port int) (string, int) {
	out, err := exec.Command("lsof", "-nP", "-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN", "-Fpc").Output()
	if err != nil {
		return "", 0
	}
	return parseLsof(string(out))
}

// parseLsof reads `lsof -Fpc` output (p<pid>, c<command> lines) and returns the first listener.
func parseLsof(out string) (string, int) {
	var pid int
	var cmd string
	for _, l := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(l, "p") && pid == 0:
			pid, _ = strconv.Atoi(l[1:])
		case strings.HasPrefix(l, "c") && cmd == "":
			cmd = l[1:]
		}
	}
	return cmd, pid
}

func wiredLimitMB() (int, error) {
	out, err := exec.Command("sysctl", "-n", "iogpu.wired_limit_mb").Output()
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}

// checkChat mirrors qwen4-serve: GPU limit, own port free, ComfyUI not running.
func (e Env) checkChat(port int) error {
	mb, err := e.WiredMB()
	if err != nil {
		return fmt.Errorf("cannot read iogpu.wired_limit_mb: %w", err)
	}
	if mb < minWiredMB {
		return fmt.Errorf("GPU memory limit too low (%d MB); run: %s", mb, wiredLine)
	}
	if who := e.PortOwner(port); who != "" {
		return fmt.Errorf("port %d busy (%s): another model server is running, stop it first (lai stop)", port, who)
	}
	if who := e.PortOwner(portComfy); who != "" {
		return fmt.Errorf("ComfyUI is running on :%d (%s); stop it first (memory)", portComfy, who)
	}
	return nil
}

// checkImage mirrors comfyui-serve: no chat model on :8080, own port free.
func (e Env) checkImage() error {
	if who := e.PortOwner(portChat); who != "" {
		return fmt.Errorf("a chat model is running on :%d (%s); stop it first (lai stop)", portChat, who)
	}
	if who := e.PortOwner(portComfy); who != "" {
		return fmt.Errorf("port %d busy (%s): ComfyUI already running?", portComfy, who)
	}
	return nil
}
