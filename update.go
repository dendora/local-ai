package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// releaseRepo is the one place the owner/repo of the official releases is named.
const releaseRepo = "dendora/local-ai"

// releaseAPI is the GitHub API base of releaseRepo; tests point updaters at a fake instead.
const releaseAPI = "https://api.github.com/repos/" + releaseRepo

// updateWait is how long a client waits for a host to come back on the new version.
const updateWait = 60 * time.Second

var errNeedForce = errors.New("this is a dev build (no release version): lai update --force replaces it with the release")

// updater replaces one lai binary with a release of releaseRepo. Everything the OS decides is a field, so tests
// run it on a temp dir.
type updater struct {
	api     string // release API base
	client  *http.Client
	goos    string
	goarch  string
	exe     string // the binary to replace
	current string // its version ("" = laiVersion())
}

func newUpdater() (*updater, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	return &updater{api: releaseAPI, client: &http.Client{Timeout: 5 * time.Minute}, goos: runtime.GOOS, goarch: runtime.GOARCH, exe: exe}, nil
}

func (u *updater) version() string {
	if u.current != "" {
		return u.current
	}
	return laiVersion()
}

// assetName is the release asset for an OS and architecture.
func assetName(goos, goarch string) string {
	n := "lai_" + goos + "_" + goarch
	if goos == "windows" {
		n += ".exe"
	}
	return n
}

// --- versions

type semver struct {
	n   [3]int
	pre string
}

// parseSemver reads vX.Y.Z[-pre]; anything else (a dev build's "abc1234 (2026-12-14)") is not a version.
func parseSemver(s string) (semver, bool) {
	var v semver
	s = strings.TrimPrefix(s, "v")
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexByte(s, '-'); i >= 0 {
		v.pre, s = s[i+1:], s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return v, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return v, false
		}
		v.n[i] = n
	}
	return v, true
}

// compareVersions is -1, 0 or 1; ok is false when either side is not a semver.
func compareVersions(a, b string) (c int, ok bool) {
	x, ok1 := parseSemver(a)
	y, ok2 := parseSemver(b)
	if !ok1 || !ok2 {
		return 0, false
	}
	for i := range x.n {
		if x.n[i] != y.n[i] {
			if x.n[i] < y.n[i] {
				return -1, true
			}
			return 1, true
		}
	}
	switch {
	case x.pre == y.pre:
		return 0, true
	case x.pre == "": // a release is newer than its prerelease
		return 1, true
	case y.pre == "":
		return -1, true
	}
	return strings.Compare(x.pre, y.pre), true
}

// --- release lookup

func (u *updater) get(url string) ([]byte, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "lai")
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 256<<20))
}

// release is the release tagged to ("" = the latest one).
func (u *updater) release(to string) (ghRelease, error) {
	var r ghRelease
	path := "/releases/latest"
	if to != "" {
		path = "/releases/tags/" + to
	}
	b, err := u.get(u.api + path)
	if err != nil {
		if to != "" {
			return r, fmt.Errorf("release %s: %w", to, err)
		}
		return r, err
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return r, err
	}
	if r.Tag == "" {
		return r, errors.New("release without a tag")
	}
	return r, nil
}

// latestTag is the newest release's tag.
func (u *updater) latestTag() (string, error) {
	r, err := u.release("")
	return r.Tag, err
}

// checksumFor reads the sha256 of name from a sha256sum-format checksums.txt.
func checksumFor(text, name string) (string, error) {
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			return strings.ToLower(f[0]), nil
		}
	}
	return "", fmt.Errorf("checksums.txt has no entry for %s", name)
}

// download fetches this OS/arch's binary of rel and verifies it against checksums.txt.
func (u *updater) download(rel ghRelease) ([]byte, error) {
	name := assetName(u.goos, u.goarch)
	asset, err := rel.find(name, name)
	if err != nil {
		return nil, fmt.Errorf("release %s has no binary for %s/%s", rel.Tag, u.goos, u.goarch)
	}
	sums, err := rel.find("checksums.txt", "checksums.txt")
	if err != nil {
		return nil, fmt.Errorf("release %s has no checksums.txt: refusing to install", rel.Tag)
	}
	text, err := u.get(sums.URL)
	if err != nil {
		return nil, err
	}
	want, err := checksumFor(string(text), name)
	if err != nil {
		return nil, err
	}
	data, err := u.get(asset.URL)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != want {
		return nil, fmt.Errorf("checksum mismatch for %s (got %s, checksums.txt says %s): binary left untouched", name, got, want)
	}
	return data, nil
}

// --- the swap

// swapBinary puts data at exe. Unix: a temp file in the same directory, chmod, rename over it (atomic). Windows
// cannot overwrite a running exe but can rename it: exe -> exe.old, new -> exe (cleanStaleOld deletes the .old
// at the next start). rename is os.Rename; tests pass a fake to see the order.
func swapBinary(exe string, data []byte, windows bool, rename func(a, b string) error) error {
	dir := filepath.Dir(exe)
	f, err := os.CreateTemp(dir, ".lai-update-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // gone after a successful rename; cleans up after a failure
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	if !windows {
		return rename(tmp, exe)
	}
	old := exe + ".old"
	os.Remove(old) // a stale one from an earlier update, unless that process still runs
	if err := rename(exe, old); err != nil {
		return err
	}
	if err := rename(tmp, exe); err != nil {
		if rerr := rename(old, exe); rerr != nil {
			return fmt.Errorf("%w (and putting the old binary back failed: %v)", err, rerr)
		}
		return err
	}
	return nil
}

// cleanStaleOld deletes the exe.old an update left on Windows; called at every start.
func cleanStaleOld(exe string) { os.Remove(exe + ".old") }

// --- the update

// updateResult is what an update (or check) found; Changed is false when nothing was or would be installed.
type updateResult struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func (r updateResult) Changed() bool { return r.From != r.To }

// plan decides what to install: the release tagged to ("" = latest). A dev build is only replaced with force;
// without --to a release that is not newer is "up to date"; with --to any other tag is allowed (downgrade).
func (u *updater) plan(to string, force bool) (ghRelease, updateResult, error) {
	rel, err := u.release(to)
	if err != nil {
		return rel, updateResult{}, err
	}
	cur := u.version()
	res := updateResult{From: cur, To: rel.Tag}
	c, comparable := compareVersions(cur, rel.Tag)
	switch {
	case !comparable:
		if !force {
			return rel, res, errNeedForce
		}
	case c == 0, c > 0 && to == "":
		res.To = cur
	}
	return rel, res, nil
}

// check reports current -> target without installing; a dev build is reported, not refused.
func (u *updater) check(to string) (updateResult, error) {
	_, res, err := u.plan(to, true)
	return res, err
}

// update installs the release and returns from -> to (equal when already up to date).
func (u *updater) update(to string, force bool) (updateResult, error) {
	rel, res, err := u.plan(to, force)
	if err != nil || !res.Changed() {
		return res, err
	}
	data, err := u.download(rel)
	if err != nil {
		return res, err
	}
	if err := swapBinary(u.exe, data, u.goos == "windows", os.Rename); err != nil {
		return res, fmt.Errorf("replace %s: %w", u.exe, err)
	}
	return res, nil
}

// --- the client: lai update

func runUpdate(reg *Registry, home string, args []string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	check := fs.Bool("check", false, "only print current -> latest")
	to := fs.String("to", "", "install this release tag (also an older one) instead of the latest")
	force := fs.Bool("force", false, "replace a dev build (it has no version to compare)")
	all := fs.Bool("all", false, "this client, then every host")
	h := hostFlag(fs)
	pos, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return fmt.Errorf("usage: lai update [--check] [--to vX.Y.Z] [--force] [--all | -H host]")
	}
	u, err := newUpdater()
	if err != nil {
		return err
	}
	set, err := LoadHosts(home)
	if err != nil {
		return err
	}
	req := updateRequest{u: u, to: *to, force: *force, check: *check, wait: updateWait, out: os.Stdout}
	if *all {
		return req.all(set.List)
	}
	if one, ok, err := set.explicit(*h); err != nil {
		return err
	} else if ok {
		return req.host(one)
	}
	return req.client()
}

type updateRequest struct {
	u     *updater
	to    string
	force bool
	check bool
	wait  time.Duration
	out   io.Writer
}

// line prints "name: from → to" (or "name: up to date (v)").
func (r updateRequest) line(name string, res updateResult, checked bool) {
	switch {
	case !res.Changed():
		fmt.Fprintf(r.out, "%s: up to date (%s)\n", name, res.From)
	case checked:
		fmt.Fprintf(r.out, "%s: %s → %s available\n", name, res.From, res.To)
	default:
		fmt.Fprintf(r.out, "%s: %s → %s\n", name, res.From, res.To)
	}
}

func (r updateRequest) client() error {
	var res updateResult
	var err error
	if r.check {
		res, err = r.u.check(r.to)
	} else {
		res, err = r.u.update(r.to, r.force)
	}
	if err != nil {
		return fmt.Errorf("client: %w", err)
	}
	r.line("client", res, r.check)
	return nil
}

// host updates one server over its API and waits until it reports the new version.
func (r updateRequest) host(h HostEntry) error {
	c := &http.Client{Timeout: 5 * time.Minute}
	if r.check {
		var st Status
		if err := call(&http.Client{Timeout: 5 * time.Second}, "GET", h.URL+"/lai/status", nil, &st); err != nil {
			return hostErr(h, err)
		}
		tag := r.to
		if tag == "" {
			var err error
			if tag, err = r.u.latestTag(); err != nil {
				return err
			}
		}
		res := updateResult{From: st.Version, To: tag}
		if c, ok := compareVersions(st.Version, tag); ok && (c == 0 || (c > 0 && r.to == "")) {
			res.To = st.Version
		}
		r.line(h.Name, res, true)
		return nil
	}
	var res updateResult
	if err := call(c, "POST", h.URL+"/lai/update", map[string]any{"to": r.to, "force": r.force}, &res); err != nil {
		var se serverError
		if errors.As(err, &se) && se.code == http.StatusNotFound {
			return fmt.Errorf("%s: this server is too old to update itself (no /lai/update): install the new lai there once by hand", h.Name)
		}
		return hostErr(h, err)
	}
	if res.Changed() {
		if err := waitVersion(h, res.To, r.wait, time.Second); err != nil {
			return err
		}
	}
	r.line(h.Name, res, false)
	return nil
}

// waitVersion polls /lai/status until the host reports version want (it is offline for a moment while restarting).
func waitVersion(h HostEntry, want string, timeout, every time.Duration) error {
	c := &http.Client{Timeout: 3 * time.Second}
	deadline := time.Now().Add(timeout)
	for {
		var st Status
		if err := call(c, "GET", h.URL+"/lai/status", nil, &st); err == nil && st.Version == want {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s: updated, but not back on %s after %s: check the server", h.Name, want, timeout)
		}
		time.Sleep(every)
	}
}

// all is this client, then every host; one line each, the error (if any) is one line too.
func (r updateRequest) all(hosts []HostEntry) error {
	failed := 0
	report := func(err error) {
		if err != nil {
			failed++
			fmt.Fprintln(r.out, err)
		}
	}
	report(r.client())
	for _, h := range hosts {
		report(r.host(h))
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d failed", failed, len(hosts)+1)
	}
	return nil
}
