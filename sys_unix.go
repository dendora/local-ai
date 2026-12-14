//go:build !windows

package main

import (
	"fmt"
	"os/exec"
	"syscall"
	"time"
)

func killPID(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }

// killTree stops the engine: SIGTERM, then SIGKILL after 10 s.
func killTree(cmd *exec.Cmd, done <-chan struct{}) error {
	cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-done:
		return nil
	case <-time.After(10 * time.Second):
	}
	cmd.Process.Kill()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
	return nil
}

// freeStalePort ends an engine or ComfyUI left on port by a lai server that was stopped hard, and says what it
// ended; "" when the port was free or held by something that is not lai's.
func freeStalePort(port int) string {
	name, pid := listener(port)
	if pid == 0 || !ours(name) {
		return ""
	}
	killPID(pid)
	return fmt.Sprintf("%s (pid %d)", name, pid)
}
