package main

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	portChat   = 15240 // lai serve on the Mac, lai server on the PC
	portEngine = 15241 // the engine behind lai server
	portImage  = 15242 // ComfyUI behind lai server (loopback only)
	portComfy  = 8188
	portWeb    = 8189

	minWiredMB = 19000
	wiredLine  = "sudo sysctl iogpu.wired_limit_mb=19456"
)

// Env holds the system lookups the guards need; tests replace them.
type Env struct {
	PortOwner  func(port int) string // "" when the port is free, else "name (pid N)"
	WiredMB    func() (int, error)   // nil where there is no wired-limit guard (Windows)
	FreeVRAMMB func() (int, error)   // nil where unknown (Mac: unified memory)
	UsedVRAMMB func() (int, error)   // GPU memory in use; nil where unknown
}

// portOwner formats the listener on a port as "name (pid N)"; "" when free.
func portOwner(port int) string {
	name, pid := listener(port)
	if pid == 0 {
		return ""
	}
	return fmt.Sprintf("%s (pid %d)", name, pid)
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

// checkChat mirrors qwen4-serve: GPU limit, own port free, ComfyUI not running.
func (e Env) checkChat(port int) error {
	if e.WiredMB != nil {
		mb, err := e.WiredMB()
		if err != nil {
			return fmt.Errorf("cannot read iogpu.wired_limit_mb: %w", err)
		}
		if mb < minWiredMB {
			return fmt.Errorf("GPU memory limit too low (%d MB); run: %s", mb, wiredLine)
		}
	}
	if who := e.PortOwner(port); who != "" {
		return fmt.Errorf("port %d busy (%s): another model server is running, stop it first (lai stop)", port, who)
	}
	if who := e.PortOwner(portComfy); who != "" {
		return fmt.Errorf("ComfyUI is running on :%d (%s); stop it first (memory)", portComfy, who)
	}
	return nil
}

// checkImage mirrors comfyui-serve: no chat model on :15240, own port free.
func (e Env) checkImage() error {
	if who := e.PortOwner(portChat); who != "" {
		return fmt.Errorf("a chat model is running on :%d (%s); stop it first (lai stop)", portChat, who)
	}
	if who := e.PortOwner(portComfy); who != "" {
		return fmt.Errorf("port %d busy (%s): ComfyUI already running?", portComfy, who)
	}
	return nil
}

// parseNetstat reads `netstat -ano -p TCP` output and returns the pid listening on port (0 if none).
// Lines look like: "  TCP    0.0.0.0:8080    0.0.0.0:0    LISTENING    1234" ([::]:8080 for IPv6).
func parseNetstat(out string, port int) int {
	suffix := ":" + strconv.Itoa(port)
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) < 5 || !strings.EqualFold(f[0], "TCP") || !strings.EqualFold(f[3], "LISTENING") || !strings.HasSuffix(f[1], suffix) {
			continue
		}
		if pid, err := strconv.Atoi(f[4]); err == nil {
			return pid
		}
	}
	return 0
}

// parseTasklist reads `tasklist /FO CSV /NH` output ("name","pid",...) and returns the first image name.
func parseTasklist(out string) string {
	l := strings.TrimSpace(strings.SplitN(out, "\n", 2)[0])
	if !strings.HasPrefix(l, `"`) {
		return ""
	}
	name, _, _ := strings.Cut(l[1:], `"`)
	return name
}

// parseNvidiaSmi reads `nvidia-smi --query-gpu=memory.free --format=csv,noheader,nounits` (MiB, one line per GPU).
func parseNvidiaSmi(out string) (int, error) {
	return strconv.Atoi(strings.TrimSpace(strings.SplitN(strings.TrimSpace(out), "\n", 2)[0]))
}
