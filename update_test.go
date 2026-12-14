package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// tamperedReleases: servers (by URL) that serve other bytes than checksums.txt names.
var tamperedReleases sync.Map

// fakeReleases serves the GitHub release API and the assets of the given tags for one OS/arch.
func fakeReleases(t *testing.T, goos, goarch string, tags ...string) (*httptest.Server, func(tag string) []byte) {
	t.Helper()
	name := assetName(goos, goarch)
	bin := func(tag string) []byte { return []byte("binary " + tag) }
	mux := http.NewServeMux()
	var srv *httptest.Server
	release := func(tag string) ghRelease {
		return ghRelease{Tag: tag, Assets: []ghAsset{
			{Name: "lai_other_arch", URL: srv.URL + "/dl/" + tag + "/lai_other_arch"},
			{Name: name, URL: srv.URL + "/dl/" + tag + "/" + name},
			{Name: "checksums.txt", URL: srv.URL + "/dl/" + tag + "/checksums.txt"},
		}}
	}
	mux.HandleFunc("/releases/latest", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, release(tags[len(tags)-1])) })
	mux.HandleFunc("/releases/tags/{tag}", func(w http.ResponseWriter, r *http.Request) {
		for _, tg := range tags {
			if tg == r.PathValue("tag") {
				writeJSON(w, 200, release(tg))
				return
			}
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/dl/{tag}/{file}", func(w http.ResponseWriter, r *http.Request) {
		tag, file := r.PathValue("tag"), r.PathValue("file")
		switch file {
		case "checksums.txt":
			sum := sha256.Sum256(bin(tag))
			fmt.Fprintf(w, "%s  %s\n%s  lai_other_arch\n", hex.EncodeToString(sum[:]), name, strings.Repeat("0", 64))
		case name:
			b := bin(tag)
			if _, bad := tamperedReleases.Load(srv.URL); bad {
				b = []byte("tampered")
			}
			w.Write(b)
		default:
			http.NotFound(w, r)
		}
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, bin
}

// testUpdater has a fake "installed" binary in a temp dir at version cur.
func testUpdater(t *testing.T, api, cur string) *updater {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "lai")
	os.WriteFile(exe, []byte("binary "+cur), 0o755)
	return &updater{api: api, client: http.DefaultClient, goos: "linux", goarch: "amd64", exe: exe, current: cur}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAssetName(t *testing.T) {
	for _, c := range []struct{ os, arch, want string }{
		{"darwin", "arm64", "lai_darwin_arm64"}, {"darwin", "amd64", "lai_darwin_amd64"},
		{"linux", "amd64", "lai_linux_amd64"}, {"linux", "arm64", "lai_linux_arm64"},
		{"windows", "amd64", "lai_windows_amd64.exe"},
	} {
		if got := assetName(c.os, c.arch); got != c.want {
			t.Errorf("%s/%s: %s", c.os, c.arch, got)
		}
	}
}

func TestUpdateDownloadsTheAssetOfThisPlatform(t *testing.T) {
	for _, p := range [][2]string{{"darwin", "arm64"}, {"windows", "amd64"}, {"linux", "arm64"}} {
		srv, bin := fakeReleases(t, p[0], p[1], "v0.1.0", "v0.2.0")
		u := testUpdater(t, srv.URL, "v0.1.0")
		u.goos, u.goarch = p[0], p[1]
		res, err := u.update("", false)
		if err != nil || res.From != "v0.1.0" || res.To != "v0.2.0" {
			t.Fatalf("%v: %+v %v", p, res, err)
		}
		if got := readFile(t, u.exe); got != string(bin("v0.2.0")) {
			t.Errorf("%v: installed %q", p, got)
		}
	}
	srv, _ := fakeReleases(t, "linux", "amd64", "v0.2.0")
	u := testUpdater(t, srv.URL, "v0.1.0")
	u.goarch = "riscv64"
	if _, err := u.update("", false); err == nil || !strings.Contains(err.Error(), "no binary for linux/riscv64") {
		t.Errorf("unsupported platform: %v", err)
	}
}

func TestChecksumMismatchLeavesTheBinary(t *testing.T) {
	srv, _ := fakeReleases(t, "linux", "amd64", "v0.1.0", "v0.2.0")
	tamperedReleases.Store(srv.URL, true)
	u := testUpdater(t, srv.URL, "v0.1.0")
	_, err := u.update("", false)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("err = %v", err)
	}
	if got := readFile(t, u.exe); got != "binary v0.1.0" {
		t.Errorf("binary changed to %q", got)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(u.exe), "*")); len(left) != 1 {
		t.Errorf("leftovers: %v", left)
	}
}

func TestUnixSwapIsOneRenameAndExecutable(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "lai")
	os.WriteFile(exe, []byte("old"), 0o644)
	var renames [][2]string
	err := swapBinary(exe, []byte("new"), false, func(a, b string) error {
		renames = append(renames, [2]string{a, b})
		return os.Rename(a, b)
	})
	if err != nil || len(renames) != 1 || renames[0][1] != exe || filepath.Dir(renames[0][0]) != dir {
		t.Fatalf("%v %v", err, renames)
	}
	st, _ := os.Stat(exe)
	if readFile(t, exe) != "new" || st.Mode().Perm() != 0o755 {
		t.Errorf("%q %v", readFile(t, exe), st.Mode())
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) != 1 {
		t.Errorf("leftovers: %v", left)
	}
}

func TestWindowsSwapRenamesTheRunningExe(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "lai.exe")
	os.WriteFile(exe, []byte("old"), 0o755)
	os.WriteFile(exe+".old", []byte("stale"), 0o644)
	var order []string
	err := swapBinary(exe, []byte("new"), true, func(a, b string) error {
		order = append(order, filepath.Base(b))
		return os.Rename(a, b)
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(order, ",") != "lai.exe.old,lai.exe" {
		t.Errorf("order %v", order)
	}
	if readFile(t, exe) != "new" || readFile(t, exe+".old") != "old" {
		t.Errorf("exe %q old %q", readFile(t, exe), readFile(t, exe+".old"))
	}
	cleanStaleOld(exe)
	if _, err := os.Stat(exe + ".old"); !os.IsNotExist(err) {
		t.Error(".old survived the next start")
	}
	if readFile(t, exe) != "new" {
		t.Error("cleanStaleOld touched the exe")
	}
}

func TestWindowsSwapPutsTheOldBinaryBack(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "lai.exe")
	os.WriteFile(exe, []byte("old"), 0o755)
	n := 0
	err := swapBinary(exe, []byte("new"), true, func(a, b string) error {
		if n++; n == 2 { // moving the new one in fails
			return errors.New("locked")
		}
		return os.Rename(a, b)
	})
	if err == nil || readFile(t, exe) != "old" {
		t.Errorf("%v, exe %q", err, readFile(t, exe))
	}
}

func TestDevBuildNeedsForce(t *testing.T) {
	srv, bin := fakeReleases(t, "linux", "amd64", "v0.1.0")
	u := testUpdater(t, srv.URL, "24d39da-dirty (2026-12-14)")
	if _, err := u.update("", false); !errors.Is(err, errNeedForce) {
		t.Fatalf("err = %v", err)
	}
	if readFile(t, u.exe) != "binary 24d39da-dirty (2026-12-14)" {
		t.Error("binary changed without --force")
	}
	if res, err := u.check(""); err != nil || res.To != "v0.1.0" || !res.Changed() {
		t.Errorf("check: %+v %v", res, err)
	}
	if res, err := u.update("", true); err != nil || res.To != "v0.1.0" {
		t.Fatalf("%+v %v", res, err)
	}
	if readFile(t, u.exe) != string(bin("v0.1.0")) {
		t.Error("not replaced with --force")
	}
}

func TestUpToDateDowngradeAndUnknownTag(t *testing.T) {
	srv, bin := fakeReleases(t, "linux", "amd64", "v0.1.0", "v0.2.0")
	u := testUpdater(t, srv.URL, "v0.2.0")
	if res, err := u.update("", false); err != nil || res.Changed() {
		t.Errorf("same version: %+v %v", res, err)
	}
	if res, err := u.update("v0.2.0", false); err != nil || res.Changed() {
		t.Errorf("--to same version: %+v %v", res, err)
	}
	if got := readFile(t, u.exe); got != "binary v0.2.0" {
		t.Errorf("up to date rewrote the binary: %q", got)
	}
	if _, err := u.update("v9.9.9", false); err == nil {
		t.Error("unknown tag accepted")
	}
	res, err := u.update("v0.1.0", false) // --to an older tag is a downgrade
	if err != nil || res.To != "v0.1.0" || readFile(t, u.exe) != string(bin("v0.1.0")) {
		t.Errorf("downgrade: %+v %v", res, err)
	}
	// a build newer than the latest release is up to date, not downgraded
	u2 := testUpdater(t, srv.URL, "v1.0.0")
	if res, _ := u2.update("", false); res.Changed() {
		t.Errorf("newer than latest: %+v", res)
	}
}

func TestCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
		ok   bool
	}{
		{"v0.1.0", "v0.1.0", 0, true}, {"v0.1.0", "v0.2.0", -1, true}, {"v0.10.0", "v0.9.0", 1, true},
		{"v1.0.0", "v0.99.99", 1, true}, {"0.1.0", "v0.1.0", 0, true}, {"v1.0.0-rc1", "v1.0.0", -1, true},
		{"v1.0.0", "v1.0.0-rc1", 1, true}, {"v1.0.0-rc1", "v1.0.0-rc2", -1, true},
		{"24d39da (2026-12-14)", "v0.1.0", 0, false}, {"dev", "v0.1.0", 0, false}, {"v1.2", "v1.2.0", 0, false},
	} {
		if got, ok := compareVersions(c.a, c.b); got != c.want || ok != c.ok {
			t.Errorf("%s vs %s: %d %v", c.a, c.b, got, ok)
		}
	}
}

// --- the server

type updateRig struct {
	srv     *httptest.Server
	u       *updater
	m       *Manager
	f       *fakeStarter
	restart chan struct{}
}

func newUpdateRig(t *testing.T, cur string, tags ...string) *updateRig {
	t.Helper()
	rel, _ := fakeReleases(t, "linux", "amd64", tags...)
	r := &updateRig{u: testUpdater(t, rel.URL, cur), f: &fakeStarter{}, restart: make(chan struct{}, 1)}
	r.m, _ = newTestManager(r.f)
	target, _ := url.Parse("http://127.0.0.1:1")
	s := newServer(r.m, testRegistry(t), Host{Engine: "strata", GPU: "cuda", IdleMinutes: 20}, target)
	s.Updater = r.u
	s.Restart = func() { r.restart <- struct{}{} }
	r.srv = httptest.NewServer(s.Handler())
	t.Cleanup(r.srv.Close)
	return r
}

func postUpdate(t *testing.T, r *updateRig, body string) (int, string) {
	t.Helper()
	resp, err := http.Post(r.srv.URL+"/lai/update", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var b bytes.Buffer
	b.ReadFrom(resp.Body)
	return resp.StatusCode, b.String()
}

func TestServerUpdateReplacesAndRestarts(t *testing.T) {
	r := newUpdateRig(t, "v0.1.0", "v0.1.0", "v0.2.0")
	code, body := postUpdate(t, r, `{}`)
	if code != 200 || !strings.Contains(body, `"from":"v0.1.0"`) || !strings.Contains(body, `"to":"v0.2.0"`) {
		t.Fatalf("%d %s", code, body)
	}
	if readFile(t, r.u.exe) != "binary v0.2.0" {
		t.Error("binary not replaced")
	}
	select {
	case <-r.restart:
	case <-time.After(2 * time.Second):
		t.Error("no restart")
	}
}

func TestServerUpdateUpToDateDoesNotRestart(t *testing.T) {
	r := newUpdateRig(t, "v0.2.0", "v0.2.0")
	if code, body := postUpdate(t, r, `{}`); code != 200 || !strings.Contains(body, `"to":"v0.2.0"`) {
		t.Fatalf("%d %s", code, body)
	}
	select {
	case <-r.restart:
		t.Error("restarted though up to date")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestServerUpdateDevBuildNeedsForce(t *testing.T) {
	r := newUpdateRig(t, "abc1234 (2026-12-14)", "v0.1.0")
	if code, _ := postUpdate(t, r, `{}`); code != 400 {
		t.Errorf("code %d", code)
	}
	if code, _ := postUpdate(t, r, `{"force":true}`); code != 200 {
		t.Errorf("code %d", code)
	}
}

func TestServerUpdateRefusesWhileBusy(t *testing.T) {
	r := newUpdateRig(t, "v0.1.0", "v0.1.0", "v0.2.0")
	done, err := r.m.Acquire("qwen4") // a request in flight
	if err != nil {
		t.Fatal(err)
	}
	if code, body := postUpdate(t, r, `{}`); code != 409 || !strings.Contains(body, "busy") {
		t.Fatalf("%d %s", code, body)
	}
	if readFile(t, r.u.exe) != "binary v0.1.0" {
		t.Error("updated while busy")
	}
	done()
	if code, _ := postUpdate(t, r, `{}`); code != 200 {
		t.Errorf("idle again: %d", code)
	}
}

func TestFinishRestart(t *testing.T) {
	run := func(supervised bool, spawnErr error) (spawned bool, code int) {
		finishRestart(supervised, func() error { spawned = true; return spawnErr }, func(c int) { code = c })
		return
	}
	if sp, code := run(true, nil); sp || code != 75 {
		t.Errorf("supervised: spawned %v code %d", sp, code)
	}
	if sp, code := run(false, nil); !sp || code != 0 {
		t.Errorf("unsupervised: spawned %v code %d", sp, code)
	}
	if _, code := run(false, errors.New("x")); code != 1 {
		t.Errorf("spawn failure: code %d", code)
	}
}

func TestListenRetryWaitsForTheOldServer(t *testing.T) {
	old, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := old.Addr().String()
	if _, err := listenRetry(addr, 0, time.Millisecond); err == nil {
		t.Fatal("busy port listened on")
	}
	go func() { time.Sleep(150 * time.Millisecond); old.Close() }()
	ln, err := listenRetry(addr, 5*time.Second, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
}

// --- the client

func TestWaitVersionWaitsThroughTheRestart(t *testing.T) {
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n++
		k := n
		mu.Unlock()
		switch {
		case k == 2: // restarting: the connection drops
			hj, _ := w.(http.Hijacker)
			c, _, _ := hj.Hijack()
			c.Close()
		case k < 4:
			w.Write([]byte(`{"state":"idle","version":"v0.1.0"}`))
		default:
			w.Write([]byte(`{"state":"idle","version":"v0.2.0"}`))
		}
	}))
	defer srv.Close()
	if err := waitVersion(HostEntry{"pc", srv.URL}, "v0.2.0", 5*time.Second, 10*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := waitVersion(HostEntry{"pc", srv.URL}, "v9", 100*time.Millisecond, 10*time.Millisecond); err == nil {
		t.Error("returned for a version that never came")
	}
}

// fakeUpdateHost is a server that answers POST /lai/update and then reports the new version.
func fakeUpdateHost(t *testing.T, from, to string) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	updated := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/lai/update":
			updated = true
			writeJSON(w, 200, map[string]string{"from": from, "to": to})
		case "/lai/status":
			v := from
			if updated {
				v = to
			}
			writeJSON(w, 200, Status{State: stIdle, Version: v})
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestClientUpdatesAHostAndWaits(t *testing.T) {
	host := fakeUpdateHost(t, "v0.1.0", "v0.2.0")
	var out bytes.Buffer
	r := updateRequest{wait: 5 * time.Second, out: &out}
	if err := r.host(HostEntry{"pc", host.URL}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "pc: v0.1.0 → v0.2.0\n" {
		t.Errorf("%q", out.String())
	}
}

func TestClientHostRefusesAndOldServer(t *testing.T) {
	busy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 409, map[string]string{"error": "busy: a request or a load is running, retry later"})
	}))
	defer busy.Close()
	r := updateRequest{wait: time.Second, out: &bytes.Buffer{}}
	if err := r.host(HostEntry{"pc", busy.URL}); err == nil || !strings.Contains(err.Error(), "pc:") || !strings.Contains(err.Error(), "busy") {
		t.Errorf("busy: %v", err)
	}
	old := httptest.NewServer(http.NotFoundHandler())
	defer old.Close()
	if err := r.host(HostEntry{"pc", old.URL}); err == nil || !strings.Contains(err.Error(), "too old") {
		t.Errorf("old server: %v", err)
	}
}

func TestUpdateAllLinesClientFirst(t *testing.T) {
	rel, _ := fakeReleases(t, "linux", "amd64", "v0.1.0", "v0.2.0")
	u := testUpdater(t, rel.URL, "v0.1.0")
	a := fakeUpdateHost(t, "v0.1.0", "v0.2.0")
	var out bytes.Buffer
	r := updateRequest{u: u, wait: 5 * time.Second, out: &out}
	err := r.all([]HostEntry{{"mac", a.URL}, {"gone", "http://127.0.0.1:1"}})
	if err == nil {
		t.Error("an offline host must make the command fail")
	}
	want := "client: v0.1.0 → v0.2.0\nmac: v0.1.0 → v0.2.0\ngone: offline\n"
	if out.String() != want {
		t.Errorf("got\n%s\nwant\n%s", out.String(), want)
	}
}

func TestCheckPrintsWithoutInstalling(t *testing.T) {
	rel, _ := fakeReleases(t, "linux", "amd64", "v0.1.0", "v0.2.0")
	u := testUpdater(t, rel.URL, "v0.1.0")
	var out bytes.Buffer
	r := updateRequest{u: u, check: true, out: &out}
	if err := r.client(); err != nil || out.String() != "client: v0.1.0 → v0.2.0 available\n" {
		t.Errorf("%v %q", err, out.String())
	}
	if readFile(t, u.exe) != "binary v0.1.0" {
		t.Error("--check installed")
	}
}

func TestVersionShowsLatest(t *testing.T) {
	if !newerThan("v0.2.0", "v0.1.0") || newerThan("v0.1.0", "v0.1.0") || newerThan("", "v0.1.0") || newerThan("v0.1.0", "v0.2.0") {
		t.Error("newerThan")
	}
	if !newerThan("v0.1.0", "abc1234 (2026-12-14)") {
		t.Error("dev build should show the latest")
	}
	rel, _ := fakeReleases(t, "linux", "amd64", "v0.1.0")
	if latestRelease2s(rel.URL) != "v0.1.0" || latestRelease2s("http://127.0.0.1:1") != "" {
		t.Error("latestRelease2s")
	}
	srv, _, _ := newTestServer(t, nil)
	var b bytes.Buffer
	printVersions(&b, nil, srv.Client(), "v99.0.0")
	if !strings.Contains(b.String(), "(latest: v99.0.0)") {
		t.Errorf("%s", b.String())
	}
}

// --- release workflow and unit text

func TestReleaseWorkflow(t *testing.T) {
	w := readFile(t, ".github/workflows/release.yml")
	for _, want := range []string{`tags: ["v*"]`, "contents: write", "go vet ./...", "go test ./...", "go-version-file: go.mod",
		"darwin/arm64", "darwin/amd64", "linux/amd64", "linux/arm64", "windows/amd64", "-trimpath", "-X main.version=", "CGO_ENABLED",
		"sha256sum", "checksums.txt", "gh release create", "GITHUB_TOKEN"} {
		if !strings.Contains(w, want) {
			t.Errorf("release.yml lacks %q", want)
		}
	}
	for _, line := range strings.Split(w, "\n") {
		if i := strings.Index(line, "uses: "); i >= 0 {
			ref := line[i+6:]
			if at := strings.Index(ref, "@"); at < 0 || len(strings.Fields(ref[at+1:])[0]) != 40 || !strings.Contains(ref, "# v") {
				t.Errorf("action not pinned to a commit with a version comment: %s", line)
			}
		}
	}
}
