//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

func realEnv() Env {
	return Env{PortOwner: portOwner, FreeVRAMMB: freeVRAMMB, UsedVRAMMB: usedVRAMMB}
}

// listener returns the image name and pid listening on a TCP port (0 when free), via netstat and tasklist.
func listener(port int) (string, int) {
	out, err := exec.Command("netstat", "-ano", "-p", "TCP").Output()
	if err != nil {
		return "", 0
	}
	pid := parseNetstat(string(out), port)
	if pid == 0 {
		return "", 0
	}
	name := "unknown"
	if o, err := exec.Command("tasklist", "/FI", "PID eq "+strconv.Itoa(pid), "/FO", "CSV", "/NH").Output(); err == nil {
		if n := parseTasklist(string(o)); n != "" {
			name = n
		}
	}
	return name, pid
}

// freeStalePort ends whatever still listens on port (an engine or ComfyUI left by a lai server that was
// stopped hard, e.g. schtasks /end) and says what it ended; "" when the port was free.
func freeStalePort(port int) string {
	name, pid := listener(port)
	if pid == 0 {
		return ""
	}
	killPID(pid)
	return fmt.Sprintf("%s (pid %d)", name, pid)
}

// killPID ends the process and its children (Windows has no SIGTERM for console programs).
func killPID(pid int) error {
	return exec.Command("taskkill", "/PID", strconv.Itoa(pid), "/T", "/F").Run()
}

// runForeground runs the engine as a child; Ctrl-C stops it, and lai exits with it.
func runForeground(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	go func() {
		<-sig
		killPID(cmd.Process.Pid)
	}()
	if err := cmd.Wait(); err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			return err
		}
	}
	return nil
}

func macOnly(what string) error {
	return fmt.Errorf("%s: not supported on Windows yet (ComfyUI is Mac-only for now)", what)
}

func freeVRAMMB() (int, error) {
	out, err := exec.Command("nvidia-smi", "--query-gpu=memory.free", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return 0, err
	}
	return parseNvidiaSmi(string(out))
}

func usedVRAMMB() (int, error) {
	out, err := exec.Command("nvidia-smi", "--query-gpu=memory.used", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return 0, err
	}
	return parseNvidiaSmi(string(out))
}

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

func memoryStatus() (memoryStatusEx, error) {
	m := memoryStatusEx{Length: uint32(unsafe.Sizeof(memoryStatusEx{}))}
	proc := syscall.NewLazyDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")
	if r, _, err := proc.Call(uintptr(unsafe.Pointer(&m))); r == 0 {
		return m, err
	}
	return m, nil
}

func freeMemory() string {
	m, err := memoryStatus()
	if err != nil {
		return "unknown"
	}
	return fmt.Sprintf("%.1f GB of %.1f GB", gb(int64(m.AvailPhys)), gb(int64(m.TotalPhys)))
}

// swapUsed reports the page file in use (total minus available page file).
func swapUsed() string {
	m, err := memoryStatus()
	if err != nil {
		return "unknown"
	}
	return fmt.Sprintf("%.1f GB page file in use", gb(int64(m.TotalPageFile-m.AvailPageFile)))
}

// killTree ends the engine and its children.
func killTree(cmd *exec.Cmd, done <-chan struct{}) error {
	err := killPID(cmd.Process.Pid)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
	return err
}

const (
	esContinuous     = 0x80000000
	esSystemRequired = 0x00000001
)

// keepAwake holds SetThreadExecutionState(ES_CONTINUOUS|ES_SYSTEM_REQUIRED) from a locked OS thread
// (the state belongs to the thread) until the returned func is called.
func keepAwake() func() {
	proc := syscall.NewLazyDLL("kernel32.dll").NewProc("SetThreadExecutionState")
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		runtime.LockOSThread()
		proc.Call(uintptr(esContinuous | esSystemRequired))
		<-stop
		proc.Call(uintptr(esContinuous))
		close(done)
		runtime.UnlockOSThread()
	}()
	return func() { close(stop); <-done }
}
