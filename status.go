package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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
	}{{portChat, "chat"}, {portEngine, "engine"}, {portImage, "image engine"}, {portComfy, "ComfyUI"}, {portWeb, "prompt page"}}
	for _, s := range servers {
		who := env.PortOwner(s.port)
		if who == "" {
			who = "-"
		} else if s.port == portChat {
			who += ", model " + runningModel()
		}
		fmt.Printf(":%d %-12s %s\n", s.port, s.what, who)
	}
	if env.WiredMB != nil {
		if mb, err := env.WiredMB(); err != nil {
			fmt.Println("GPU limit:    unknown:", err)
		} else if mb < minWiredMB {
			fmt.Printf("GPU limit:    %d MB, too low; run: %s\n", mb, wiredLine)
		} else {
			fmt.Printf("GPU limit:    %d MB\n", mb)
		}
	}
	if env.FreeVRAMMB != nil {
		if mb, err := env.FreeVRAMMB(); err != nil {
			fmt.Println("free VRAM:    unknown:", err)
		} else {
			fmt.Printf("free VRAM:    %d MB\n", mb)
		}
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

// runStop terminates the processes listening on lai's ports. Foreign processes are left alone.
func runStop(reg *Registry, home string, args []string) error {
	stopped := 0
	if st, ok := readState(home); ok {
		if eng, err := engineByName(st.Engine); err == nil && st.Engine == "strata" {
			fmt.Printf("stopping %s (lai chat %s)\n", st.Engine, st.Model)
			if err := eng.Stop(); err != nil {
				return fmt.Errorf("stop %s: %w", st.Engine, err)
			}
			os.Remove(statePath(home))
			stopped++
		}
	}
	for _, port := range []int{portChat, portEngine, portImage, portComfy, portWeb} {
		cmd, pid := listener(port)
		who := fmt.Sprintf("%s (pid %d)", cmd, pid)
		if pid == 0 {
			continue
		}
		if port == portChat && strings.TrimSuffix(strings.ToLower(cmd), ".exe") == "lai" {
			fmt.Printf(":%d is lai server, leaving it (lai unload frees the model; stopping its engine below)\n", port)
			continue
		}
		if !ours(cmd) {
			fmt.Printf(":%d held by %s, not a lai process, leaving it\n", port, who)
			continue
		}
		if err := killPID(pid); err != nil {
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
	c := strings.TrimSuffix(strings.ToLower(cmd), ".exe")
	return c == "llama-server" || c == "bel-server" || c == "lai" || strings.HasPrefix(c, "python")
}
