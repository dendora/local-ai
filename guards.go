package main

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const (
	portChat   = 15240 // lai server (the API clients and OpenCode use)
	portEngine = 15241 // the engine behind lai server (loopback only)
	portImage  = 15242 // ComfyUI behind lai server (loopback only)

	minWiredMB = 19000
	wiredLine  = "sudo sysctl iogpu.wired_limit_mb=19456"
)

// refusal is a start that is not allowed right now (GPU limit too low, port taken): the API answers 409.
type refusal struct{ msg string }

func (e refusal) Error() string { return e.msg }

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

// checkChat is what must hold before an engine starts: the GPU wired limit is high enough (Mac) and the port is free.
func (e Env) checkChat(port int) error {
	if e.WiredMB != nil {
		mb, err := e.WiredMB()
		if err != nil {
			return fmt.Errorf("cannot read iogpu.wired_limit_mb: %w", err)
		}
		if mb < minWiredMB {
			return refusal{fmt.Sprintf("GPU memory limit too low (%d MB); run: %s", mb, wiredLine)}
		}
	}
	if who := e.PortOwner(port); who != "" {
		return refusal{fmt.Sprintf("port %d busy (%s): another process holds the engine's port", port, who)}
	}
	return nil
}

// ours: a process name lai starts on its engine and ComfyUI ports (a Windows image name or lsof's name, which
// may be cut short, so prefixes).
func ours(name string) bool {
	c := strings.TrimSuffix(strings.ToLower(name), ".exe")
	return strings.HasPrefix(c, "llama-ser") || strings.HasPrefix(c, "bel-serve") || strings.HasPrefix(c, "python") || c == "lai"
}

// parseSS reads `ss -H -ltnp` output and returns the first listener as (name, pid); the process column looks
// like users:(("llama-server",pid=1234,fd=3)).
func parseSS(out string) (string, int) {
	for _, l := range strings.Split(out, "\n") {
		i := strings.Index(l, `users:(("`)
		if i < 0 {
			continue
		}
		rest := l[i+len(`users:(("`):]
		name, after, ok := strings.Cut(rest, `"`)
		if !ok {
			continue
		}
		if _, p, ok := strings.Cut(after, "pid="); ok {
			if end := strings.IndexAny(p, ",)"); end > 0 {
				if pid, err := strconv.Atoi(p[:end]); err == nil {
					return name, pid
				}
			}
		}
	}
	return "", 0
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

// checkWiredAtStart warns when the GPU memory limit is too low for the chat models (macOS) and, when lai server
// was started from a terminal, offers to run the sysctl through sudo now (sudo asks for the password; lai never
// elevates on its own). The setting lasts until reboot; lai setup prepares the boot LaunchDaemon that keeps it.
func checkWiredAtStart(wired func() (int, error), in io.Reader, out io.Writer, interactive bool, run func(args ...string) error) {
	if wired == nil {
		return
	}
	mb, err := wired()
	if err != nil || mb >= minWiredMB {
		return
	}
	fmt.Fprintf(out, "lai server: GPU memory limit is %d MB, chat models need %d: loads will be refused until it is raised.\n  run: %s   (until reboot; lai setup --server keeps it across reboots)\n", mb, minWiredMB, wiredLine)
	if !interactive {
		return
	}
	fmt.Fprint(out, "Run it now with sudo? [y/N] ")
	ans, _ := bufio.NewReader(in).ReadString('\n')
	if a := strings.ToLower(strings.TrimSpace(ans)); a != "y" && a != "yes" {
		return
	}
	if err := run(strings.Fields(wiredLine)...); err != nil {
		fmt.Fprintln(out, "lai server: sudo failed:", err)
		return
	}
	if mb, err := wired(); err == nil {
		fmt.Fprintf(out, "lai server: GPU memory limit now %d MB\n", mb)
	}
}
