package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func runList(reg *Registry, home string, args []string) error {
	for _, it := range reg.Items() {
		var size int64
		have := 0
		for _, lf := range it.Files {
			if st, err := os.Stat(lf.Path); err == nil {
				have++
				size += st.Size()
			}
		}
		state := "not downloaded"
		switch {
		case have == len(it.Files):
			state = "downloaded"
		case have > 0:
			state = fmt.Sprintf("partial (%d/%d files)", have, len(it.Files))
		}
		fmt.Printf("%-12s %-16s %6.1f GB  %s\n", it.Key, state, gb(size), it.Name)
	}
	return nil
}

func runStatus(reg *Registry, home string, args []string) error {
	env := realEnv()
	servers := []struct {
		port int
		what string
	}{{portChat, "chat"}, {portComfy, "ComfyUI"}, {portWeb, "prompt page"}}
	for _, s := range servers {
		who := env.PortOwner(s.port)
		if who == "" {
			who = "-"
		} else if s.port == portChat {
			who += ", model " + runningModel()
		}
		fmt.Printf(":%d %-12s %s\n", s.port, s.what, who)
	}
	if mb, err := env.WiredMB(); err != nil {
		fmt.Println("GPU limit:    unknown:", err)
	} else if mb < minWiredMB {
		fmt.Printf("GPU limit:    %d MB, too low; run: %s\n", mb, wiredLine)
	} else {
		fmt.Printf("GPU limit:    %d MB\n", mb)
	}
	fmt.Printf("free memory:  %s\n", freeMemory())
	fmt.Printf("swap:         %s\n", swapUsed())
	return nil
}

// runningModel asks llama-server which model file it serves.
func runningModel() string {
	c := http.Client{Timeout: time.Second}
	resp, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d/v1/models", portChat))
	if err != nil {
		return "unknown"
	}
	defer resp.Body.Close()
	var v struct{ Data []struct{ ID string } }
	if json.NewDecoder(resp.Body).Decode(&v) != nil || len(v.Data) == 0 {
		return "unknown"
	}
	return filepath.Base(v.Data[0].ID)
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

// runStop terminates the processes listening on lai's ports. Foreign processes are left alone.
func runStop(reg *Registry, home string, args []string) error {
	stopped := 0
	for _, port := range []int{portChat, portComfy, portWeb} {
		cmd, pid := lsofOwner(port)
		who := fmt.Sprintf("%s (pid %d)", cmd, pid)
		if pid == 0 {
			continue
		}
		if !ours(cmd) {
			fmt.Printf(":%d held by %s, not a lai process, leaving it\n", port, who)
			continue
		}
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
			return fmt.Errorf("stop %s: %w", who, err)
		}
		fmt.Printf("stopped %s on :%d\n", who, port)
		stopped++
	}
	if stopped == 0 {
		fmt.Println("nothing to stop")
	}
	return nil
}

func ours(cmd string) bool {
	c := strings.ToLower(cmd)
	return c == "llama-server" || c == "lai" || strings.HasPrefix(c, "python")
}
