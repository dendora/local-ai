package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Progress of a pull, one JSON line each on POST /lai/pull (see handlePull) and in the client's output.
const (
	pullVerifying  = "verifying"  // File exists, its sha256 is being checked
	pullOK         = "ok"         // File exists and is right
	pullLinked     = "linked"     // File hardlinked from Note, a verified twin
	pullDownloaded = "downloaded" // File downloaded and verified
	pullProgress   = "progress"   // Done of Total bytes of File
	pullRetry      = "retry"      // a download failed; Note says why, it resumes
	pullDone       = "done"       // all files are there
)

// PullEvent is one progress line; Error ends the stream with a failure.
type PullEvent struct {
	File   string `json:"file,omitempty"`
	Status string `json:"status,omitempty"`
	Done   int64  `json:"done,omitempty"`
	Total  int64  `json:"total,omitempty"`
	Note   string `json:"note,omitempty"`
	Error  string `json:"error,omitempty"`
}

// pullFiles lists the files a server with this engine and GPU needs for a model name: a chat model's files and
// drafter for that engine (the build it runs: uncensored -> uncensored-gsq on strata), or a picture model's files.
func (r *Registry) pullFiles(name, engine, gpu string) ([]LocalFile, error) {
	if im, ok := r.Image[name]; ok {
		if !im.imageRunnable(gpu) {
			return nil, fmt.Errorf("%s does not run on this server (%s GPU)", name, gpu)
		}
		it, err := r.Item(name)
		return it.Files, err
	}
	run, err := r.serverRun(name, engine, gpu)
	if err != nil {
		return nil, err
	}
	var out []LocalFile
	for i, f := range run.Chat.Files {
		out = append(out, LocalFile{run.Chat.paths()[i], f})
	}
	if run.HasDrafter {
		out = append(out, LocalFile{run.Drafter.path(), run.Drafter.File})
	}
	return out, nil
}

// handlePull is POST /lai/pull {"model"}: downloads and verifies the model's files on this server's disk and streams
// PullEvent lines (NDJSON); the last line is {"status":"done"} or {"error":...}. One pull at a time.
func (s *Server) handlePull(w http.ResponseWriter, r *http.Request) {
	var req struct{ Model string }
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "bad JSON: " + err.Error()})
		return
	}
	files, err := s.Reg.pullFiles(req.Model, s.Host.Engine, s.Host.GPU)
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": err.Error()})
		return
	}
	if !s.pullMu.TryLock() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "another pull is running"})
		return
	}
	defer s.pullMu.Unlock()
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	fl, _ := w.(http.Flusher)
	enc := json.NewEncoder(w)
	rep := func(ev PullEvent) {
		enc.Encode(ev)
		if fl != nil {
			fl.Flush()
		}
	}
	if err := pullAll(r.Context(), s.Reg, files, rep); err != nil {
		rep(PullEvent{Error: err.Error()})
		return
	}
	rep(PullEvent{Status: pullDone})
}

// pullAll downloads and verifies files, reporting progress; ctx ends it (the client went away: a .part file stays and resumes).
func pullAll(ctx context.Context, reg *Registry, files []LocalFile, rep func(PullEvent)) error {
	for _, lf := range files {
		if err := pullFile(ctx, lf, reg.twins(lf), rep); err != nil {
			return err
		}
	}
	return nil
}

// twins are the other places the registry keeps a file with the same sha256 (one shard shared by two models).
func (r *Registry) twins(lf LocalFile) []string {
	var out []string
	for _, it := range r.Items() {
		for _, o := range it.Files {
			if o.File.SHA256 == lf.File.SHA256 && o.Path != lf.Path {
				out = append(out, o.Path)
			}
		}
	}
	return out
}

// pullFile downloads one file (resuming a .part file) and verifies its sha256.
// A file that already exists is only verified, never overwritten. A verified twin on disk is
// hardlinked instead of downloaded (no extra disk space).
func pullFile(ctx context.Context, lf LocalFile, twins []string, rep func(PullEvent)) error {
	name := filepath.Base(lf.Path)
	if _, err := os.Stat(lf.Path); err == nil {
		rep(PullEvent{File: name, Status: pullVerifying})
		sum, err := fileSHA256(lf.Path)
		if err != nil {
			return err
		}
		if sum != lf.File.SHA256 {
			return fmt.Errorf("%s exists but its sha256 is %s, expected %s; not touching it", lf.Path, sum, lf.File.SHA256)
		}
		rep(PullEvent{File: name, Status: pullOK})
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(lf.Path), 0o755); err != nil {
		return err
	}
	for _, t := range twins {
		if sum, err := fileSHA256(t); err == nil && sum == lf.File.SHA256 && os.Link(t, lf.Path) == nil {
			rep(PullEvent{File: name, Status: pullLinked, Note: t})
			return nil
		}
	}
	part := lf.Path + ".part"
	var err error
	for try := 1; try <= downloadTries; try++ {
		if err = download(ctx, lf.File.URL, part, rep); err == nil {
			break
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rep(PullEvent{File: name, Status: pullRetry, Note: fmt.Sprintf("%v (try %d of %d)", err, try, downloadTries)})
	}
	if err != nil {
		return err
	}
	sum, err := fileSHA256(part)
	if err != nil {
		return err
	}
	if sum != lf.File.SHA256 {
		os.Remove(part)
		return fmt.Errorf("%s: sha256 mismatch (got %s, want %s); partial file deleted", name, sum, lf.File.SHA256)
	}
	rep(PullEvent{File: name, Status: pullDownloaded})
	return os.Rename(part, lf.Path)
}

const downloadTries = 5

// stallTimeout ends a download that receives nothing for this long; pullFile resumes it.
var stallTimeout = 60 * time.Second

// progressEvery is how often a running download reports (shortened in tests).
var progressEvery = 2 * time.Second

func download(parent context.Context, url, part string, rep func(PullEvent)) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stall := time.AfterFunc(stallTimeout, cancel)
	defer stall.Stop()
	var have int64
	if st, err := os.Stat(part); err == nil {
		have = st.Size()
	}
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	if tok := os.Getenv("HF_TOKEN"); tok != "" && strings.HasSuffix(req.URL.Hostname(), "huggingface.co") {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	flags := os.O_WRONLY | os.O_CREATE
	switch resp.StatusCode {
	case http.StatusPartialContent:
		flags |= os.O_APPEND
	case http.StatusOK:
		flags |= os.O_TRUNC
		have = 0
	case http.StatusRequestedRangeNotSatisfiable:
		return nil // .part is already complete; the checksum decides
	default:
		return fmt.Errorf("download %s: HTTP %d", url, resp.StatusCode)
	}
	f, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	total := have + resp.ContentLength
	done, last := have, time.Now()
	buf := make([]byte, 1<<20)
	for {
		n, rerr := resp.Body.Read(buf)
		stall.Reset(stallTimeout)
		if _, err := f.Write(buf[:n]); err != nil {
			return err
		}
		done += int64(n)
		if time.Since(last) > progressEvery {
			rep(PullEvent{File: strings.TrimSuffix(filepath.Base(part), ".part"), Status: pullProgress, Done: done, Total: total})
			last = time.Now()
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil && parent.Err() != nil {
			return parent.Err()
		}
		if rerr != nil && ctx.Err() != nil {
			return fmt.Errorf("download stalled for %s", stallTimeout)
		}
		if rerr != nil {
			return fmt.Errorf("download interrupted (run lai pull again to resume): %w", rerr)
		}
	}
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func gb(n int64) float64 { return float64(n) / 1e9 }
