package main

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"time"
)

// handleUpdate is POST /lai/update {"to","force"}: this server replaces its own binary with a release of this
// repo (checksum-verified), answers {"from","to"} and restarts. 409 while a request, picture, load or pull is running.
func (s *Server) handleUpdate(w http.ResponseWriter, r *http.Request) {
	if s.Updater == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "this server cannot update itself"})
		return
	}
	var req struct {
		To    string `json:"to"`
		Force bool   `json:"force"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, 400, map[string]string{"error": "bad JSON: " + err.Error()})
		return
	}
	if !s.pullMu.TryLock() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "busy: a download is running, retry later"})
		return
	}
	if s.M.Busy() {
		s.pullMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]string{"error": "busy: a request or a load is running, retry later"})
		return
	}
	res, err := s.Updater.update(req.To, req.Force)
	if err != nil {
		s.pullMu.Unlock()
		code := http.StatusInternalServerError
		if errors.Is(err, errNeedForce) {
			code = http.StatusBadRequest
		}
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	if !res.Changed() {
		s.pullMu.Unlock()
		writeJSON(w, 200, res)
		return
	}
	writeJSON(w, 200, res) // pullMu stays locked: no pull starts while this process is going away
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	if s.Restart != nil {
		go s.Restart()
	}
}

// exitSupervised is the exit code that tells a supervisor (LaunchAgent, systemd) to start the new binary.
const exitSupervised = 75

// restartEnv marks the process an update started: it may have to wait for its predecessor to free the port.
const restartEnv = "LAI_RESTARTED"

// finishRestart ends this process after the model is unloaded and the listener closed: under a supervisor
// (LAI_SUPERVISED=1) with code 75, else by starting the new binary with the same arguments, detached, and exit 0.
func finishRestart(supervised bool, spawn func() error, exit func(int)) {
	if supervised {
		exit(exitSupervised)
		return
	}
	if err := spawn(); err != nil {
		os.Stderr.WriteString("lai server: starting the new binary failed: " + err.Error() + "\n")
		exit(1) // a task or unit with a restart policy brings the new binary up
		return
	}
	exit(0)
}

// restartServer is the real Server.Restart: free the GPU, close the listener, then finishRestart.
func restartServer(m *Manager, srv *http.Server, exe string) {
	time.Sleep(200 * time.Millisecond) // let the answer reach the client
	m.Unload()                         // stops the chat engine or ComfyUI, whichever holds the slot
	srv.Close()                        // the listener is closed before the child starts
	finishRestart(os.Getenv("LAI_SUPERVISED") == "1", func() error {
		cmd := exec.Command(exe, os.Args[1:]...)
		cmd.Env = append(os.Environ(), restartEnv+"=1")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		cmd.SysProcAttr = detachedAttr(true)
		if err := cmd.Start(); err != nil {
			// the job may not allow breakaway: a detached child of the job still outlives this process
			cmd = exec.Command(exe, os.Args[1:]...)
			cmd.Env = append(os.Environ(), restartEnv+"=1")
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			cmd.SysProcAttr = detachedAttr(false)
			if err := cmd.Start(); err != nil {
				return err
			}
		}
		return cmd.Process.Release()
	}, os.Exit)
}

// listenRetry listens on addr; wait > 0 keeps retrying that long while the port is busy (the old server of an
// update is still closing it).
func listenRetry(addr string, wait, every time.Duration) (net.Listener, error) {
	deadline := time.Now().Add(wait)
	for {
		ln, err := net.Listen("tcp", addr)
		if err == nil || time.Now().After(deadline) {
			return ln, err
		}
		time.Sleep(every)
	}
}
