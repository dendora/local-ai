package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func runPull(reg *Registry, home string, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: lai pull <model>")
	}
	it, err := reg.Item(args[0])
	if err != nil {
		return err
	}
	for _, lf := range it.Files {
		if err := pullFile(lf, reg.twins(lf)); err != nil {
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
func pullFile(lf LocalFile, twins []string) error {
	name := filepath.Base(lf.Path)
	if _, err := os.Stat(lf.Path); err == nil {
		fmt.Printf("%s: verifying\n", name)
		sum, err := fileSHA256(lf.Path)
		if err != nil {
			return err
		}
		if sum != lf.File.SHA256 {
			return fmt.Errorf("%s exists but its sha256 is %s, expected %s; not touching it", lf.Path, sum, lf.File.SHA256)
		}
		fmt.Printf("%s: ok\n", name)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(lf.Path), 0o755); err != nil {
		return err
	}
	for _, t := range twins {
		if sum, err := fileSHA256(t); err == nil && sum == lf.File.SHA256 && os.Link(t, lf.Path) == nil {
			fmt.Printf("%s: linked from %s, sha256 ok\n", name, t)
			return nil
		}
	}
	part := lf.Path + ".part"
	var err error
	for try := 1; try <= downloadTries; try++ {
		if err = download(lf.File.URL, part); err == nil {
			break
		}
		fmt.Fprintf(os.Stderr, "\n%s: %v (try %d of %d)\n", name, err, try, downloadTries)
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
	fmt.Printf("%s: downloaded, sha256 ok\n", name)
	return os.Rename(part, lf.Path)
}

const downloadTries = 5

// stallTimeout ends a download that receives nothing for this long; pullFile resumes it.
var stallTimeout = 60 * time.Second

func download(url, part string) error {
	ctx, cancel := context.WithCancel(context.Background())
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
		if time.Since(last) > 2*time.Second {
			fmt.Fprintf(os.Stderr, "\r%s: %.1f / %.1f GB", filepath.Base(part), gb(done), gb(total))
			last = time.Now()
		}
		if rerr == io.EOF {
			fmt.Fprintln(os.Stderr)
			return nil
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
