//go:build darwin

package main

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

func realEnv() Env {
	return Env{PortOwner: portOwner, WiredMB: wiredLimitMB}
}

// listener returns the command and pid listening on a TCP port (0 when free), via lsof.
func listener(port int) (string, int) {
	out, err := exec.Command("lsof", "-nP", "+c", "0", "-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN", "-Fpc").Output()
	if err != nil {
		return "", 0
	}
	return parseLsof(string(out))
}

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

// keepAwake stops idle sleep while a model is loaded (caffeinate -i -w <our pid>); the returned func ends it.
func keepAwake() func() {
	c := exec.Command("caffeinate", "-i", "-w", strconv.Itoa(os.Getpid()))
	if c.Start() != nil {
		return func() {}
	}
	return func() { c.Process.Kill(); c.Wait() }
}
