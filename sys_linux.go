//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

func realEnv() Env {
	e := Env{PortOwner: portOwner}
	if have("nvidia-smi") {
		e.FreeVRAMMB, e.UsedVRAMMB = freeVRAMMB, usedVRAMMB
	}
	return e
}

// listener returns the command and pid listening on a TCP port (0 when free): lsof when installed, else ss.
func listener(port int) (string, int) {
	if have("lsof") {
		out, err := exec.Command("lsof", "-nP", "+c", "0", "-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN", "-Fpc").Output()
		if err != nil {
			return "", 0
		}
		return parseLsof(string(out))
	}
	out, err := exec.Command("ss", "-H", "-ltnp", "sport = :"+strconv.Itoa(port)).Output()
	if err != nil {
		return "", 0
	}
	return parseSS(string(out))
}

// freeMemory is MemAvailable of MemTotal from /proc/meminfo.
func freeMemory() string {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return "unknown"
	}
	avail, total := meminfoKB(string(b), "MemAvailable"), meminfoKB(string(b), "MemTotal")
	if total == 0 {
		return "unknown"
	}
	return fmt.Sprintf("%.1f GB of %.1f GB", gb(avail*1024), gb(total*1024))
}

func meminfoKB(s, key string) int64 {
	for _, l := range strings.Split(s, "\n") {
		if f := strings.Fields(l); len(f) >= 2 && f[0] == key+":" {
			n, _ := strconv.ParseInt(f[1], 10, 64)
			return n
		}
	}
	return 0
}

// keepAwake blocks idle sleep while a model is loaded, with systemd-inhibit when it exists (the child ends
// with this process); the returned func ends it. Without systemd-inhibit the machine sleeps as it likes.
func keepAwake() func() {
	if !have("systemd-inhibit") || !have("tail") {
		return func() {}
	}
	c := exec.Command("systemd-inhibit", "--what=sleep:idle", "--who=lai", "--why=a model is loaded", "--mode=block",
		"tail", "--pid="+strconv.Itoa(os.Getpid()), "-f", "/dev/null")
	if c.Start() != nil {
		return func() {}
	}
	return func() { c.Process.Kill(); c.Wait() }
}
