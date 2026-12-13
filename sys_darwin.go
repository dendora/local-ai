//go:build darwin

package main

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

func realEnv() Env {
	return Env{PortOwner: portOwner, WiredMB: wiredLimitMB}
}

// listener returns the command and pid listening on a TCP port (0 when free), via lsof.
func listener(port int) (string, int) {
	out, err := exec.Command("lsof", "-nP", "-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN", "-Fpc").Output()
	if err != nil {
		return "", 0
	}
	return parseLsof(string(out))
}

func killPID(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }

// runForeground replaces this process with the engine (Ctrl-C stops it).
func runForeground(cmd *exec.Cmd) error {
	return syscall.Exec(cmd.Path, cmd.Args, os.Environ())
}

// macOnly gates the ComfyUI features.
func macOnly(string) error { return nil }

func wiredLimitMB() (int, error) {
	out, err := exec.Command("sysctl", "-n", "iogpu.wired_limit_mb").Output()
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}

var pagesRe = regexp.MustCompile(`(?m)^Pages (free|inactive|speculative):\s+(\d+)`)

// freeMemory sums free, inactive and speculative pages from vm_stat.
func freeMemory() string {
	out, err := exec.Command("vm_stat").Output()
	if err != nil {
		return "unknown"
	}
	pageSize := int64(16384)
	if m := regexp.MustCompile(`page size of (\d+) bytes`).FindStringSubmatch(string(out)); m != nil {
		pageSize, _ = strconv.ParseInt(m[1], 10, 64)
	}
	var pages int64
	for _, m := range pagesRe.FindAllStringSubmatch(string(out), -1) {
		n, _ := strconv.ParseInt(m[2], 10, 64)
		pages += n
	}
	return fmt.Sprintf("%.1f GB (free + inactive)", gb(pages*pageSize))
}

func swapUsed() string {
	out, err := exec.Command("sysctl", "-n", "vm.swapusage").Output()
	if err != nil {
		return "unknown"
	}
	if m := regexp.MustCompile(`used = (\S+)`).FindStringSubmatch(string(out)); m != nil {
		return m[1] + " used"
	}
	return strings.TrimSpace(string(out))
}
