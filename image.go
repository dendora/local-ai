package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
)

func runImage(reg *Registry, home string, args []string) error {
	if err := macOnly("lai image"); err != nil {
		return err
	}
	im := reg.Image["qwen-image"]
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if err := realEnv().checkImage(); err != nil {
		return err
	}
	py := filepath.Join(im.Home, ".venv", "bin", "python")
	if _, err := os.Stat(py); err != nil {
		return fmt.Errorf("ComfyUI not set up at %s: run lai setup", im.Home)
	}
	// Prompt page lives in this process, so it stops with ComfyUI.
	if ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", portWeb)); err == nil {
		go http.Serve(ln, webHandler{imageOutputDir(im), im.Defaults.Steps})
		fmt.Printf("prompt page: http://127.0.0.1:%d\n", portWeb)
	}
	cmd := exec.Command(py, append([]string{"main.py", "--listen", "127.0.0.1", "--port", fmt.Sprint(portComfy)}, args...)...)
	cmd.Dir = im.Home
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() { cmd.Process.Signal(<-sig) }()
	if err := cmd.Wait(); err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			return err
		}
	}
	return nil
}
