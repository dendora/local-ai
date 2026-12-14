package main

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestHostsLoadSaveKeepsFileOrder(t *testing.T) {
	home := t.TempDir()
	set, err := LoadHosts(home)
	if err != nil || set.FromFile || !reflect.DeepEqual(set.List, []HostEntry{{"local", "http://127.0.0.1:15240"}}) {
		t.Fatalf("no file: %+v %v", set, err)
	}
	// names sort differently from the file: the file's order is kept
	setHosts(t, home, "default = \"mac\"\n\n[hosts.zeta]\nurl = \"http://z:15240/\"\n\n[hosts.mac]\nurl = \"http://127.0.0.1:15240\"\n\n[hosts.alpha]\nurl = \"https://a.example:443\"\n")
	set, err = LoadHosts(home)
	want := []HostEntry{{"zeta", "http://z:15240"}, {"mac", "http://127.0.0.1:15240"}, {"alpha", "https://a.example:443"}}
	if err != nil || !set.FromFile || !reflect.DeepEqual(set.List, want) || set.Default != "mac" {
		t.Fatalf("%+v %v", set, err)
	}
	if err := set.Save(home); err != nil {
		t.Fatal(err)
	}
	again, err := LoadHosts(home)
	if err != nil || !reflect.DeepEqual(again, set) {
		t.Errorf("save/load differs: %+v %v", again, err)
	}
	// the default host is the named one, else the first
	if set.defaultEntry().Name != "mac" {
		t.Errorf("default %v", set.defaultEntry())
	}
	set.Default = ""
	if set.defaultEntry().Name != "zeta" {
		t.Errorf("first host is the default: %v", set.defaultEntry())
	}
	// removing every host removes the file: back to the implicit local host
	set.List = nil
	if err := set.Save(home); err != nil || exists(hostsPath(home)) {
		t.Errorf("empty set must remove the file: %v", err)
	}
}

func TestHostsFileErrors(t *testing.T) {
	for toml, want := range map[string]string{
		"default = \"x\"\n[hosts.a]\nurl = \"http://a:1\"\n": "default \"x\" is not one of the hosts",
		"[hosts.a]\nurl = \"a:15240\"\n":                     "not a server address",
		"[hosts.a]\n":                                        "not a server address",
		"[hosts.\"b c\"]\nurl = \"http://a:1\"\n":            "host name",
		"[hosts\n": "hosts.toml",
	} {
		home := t.TempDir()
		setHosts(t, home, toml)
		if _, err := LoadHosts(home); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", toml, err, want)
		}
	}
}

func TestHostAddRmUse(t *testing.T) {
	home := t.TempDir()
	var out bytes.Buffer
	run := func(args ...string) error {
		set, _ := LoadHosts(home)
		switch args[0] {
		case "add":
			return hostAdd(home, set, args[1], args[2], &out)
		case "rm":
			return hostRm(home, set, args[1])
		}
		return hostUse(home, set, args[1])
	}
	// add on a fresh machine: the file lists exactly what was added, the first one is the default
	if err := run("add", "gpu-box", "http://192.168.1.20:15240/"); err != nil {
		t.Fatal(err)
	}
	set, _ := LoadHosts(home)
	if !set.FromFile || !reflect.DeepEqual(set.List, []HostEntry{{"gpu-box", "http://192.168.1.20:15240"}}) || set.Default != "gpu-box" {
		t.Fatalf("%+v", set)
	}
	if err := run("add", "mac", "http://127.0.0.1:15240"); err != nil {
		t.Fatal(err)
	}
	if err := run("add", "mac", "http://x:1"); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Errorf("duplicate: %v", err)
	}
	if err := run("add", "bad name", "http://x:1"); err == nil {
		t.Error("bad name")
	}
	if err := run("add", "x", "not a url"); err == nil {
		t.Error("bad url")
	}
	if err := run("use", "mac"); err != nil {
		t.Fatal(err)
	}
	if set, _ = LoadHosts(home); set.Default != "mac" || set.names() != "gpu-box, mac" {
		t.Errorf("%+v", set)
	}
	if err := run("use", "nope"); err == nil {
		t.Error("use unknown")
	}
	if err := run("rm", "mac"); err != nil { // the default goes: the first host takes over
		t.Fatal(err)
	}
	if set, _ = LoadHosts(home); set.Default != "" || set.defaultEntry().Name != "gpu-box" {
		t.Errorf("%+v", set)
	}
	if err := run("rm", "nope"); err == nil {
		t.Error("rm unknown")
	}
	if err := run("rm", "gpu-box"); err != nil || exists(hostsPath(home)) {
		t.Errorf("last host removed: %v", err)
	}
	// no file: `use local` writes the implicit host out as the default
	if err := run("use", "local"); err != nil || !exists(hostsPath(home)) {
		t.Errorf("use local: %v", err)
	}
	// usage errors
	if err := runHost(nil, home, nil); err == nil || !strings.Contains(err.Error(), "usage: lai host") {
		t.Errorf("%v", err)
	}
	if err := runHost(nil, home, []string{"add", "x"}); err == nil {
		t.Error("add needs a url")
	}
}

func TestHostFindAndExplicit(t *testing.T) {
	set := HostSet{List: []HostEntry{{"gpu-box", "http://g:15240"}, {"mac", "http://m:15240"}}, FromFile: true}
	if h, err := set.find("mac"); err != nil || h.URL != "http://m:15240" {
		t.Errorf("%v %v", h, err)
	}
	if h, err := set.find("http://other:9/"); err != nil || h != (HostEntry{"http://other:9", "http://other:9"}) {
		t.Errorf("a url is a host of its own: %v %v", h, err)
	}
	if _, err := set.find("nope"); err == nil || !strings.Contains(err.Error(), "lai host add nope") {
		t.Errorf("%v", err)
	}
	t.Setenv(hostEnv, "")
	if _, ok, _ := set.explicit(""); ok {
		t.Error("nothing set")
	}
	t.Setenv(hostEnv, "mac")
	if h, ok, err := set.explicit(""); !ok || err != nil || h.Name != "mac" {
		t.Errorf("LAI_HOST: %v %v %v", h, ok, err)
	}
	if h, _, _ := set.explicit("gpu-box"); h.Name != "gpu-box" {
		t.Errorf("-H wins over LAI_HOST: %v", h)
	}
	t.Setenv(hostEnv, "nope")
	if _, _, err := set.explicit(""); err == nil {
		t.Error("LAI_HOST naming nothing must fail")
	}
}

func TestHostTomlServerKeyMoved(t *testing.T) {
	home := t.TempDir()
	os.MkdirAll(filepath.Dir(hostPath(home)), 0o755)
	os.WriteFile(hostPath(home), []byte("server = \"http://x:15240\"\n"), 0o644)
	if _, err := LoadHost(home); err == nil || !strings.Contains(err.Error(), "lai host add") {
		t.Errorf("%v", err)
	}
	os.WriteFile(hostPath(home), []byte("gpu = \"cpu\"\nengine = \"llamacpp\"\n"), 0o644)
	if h, err := LoadHost(home); err != nil || h.GPU != "cpu" {
		t.Errorf("cpu server: %+v %v", h, err)
	}
	if h := defaultHost(); h.Engine == "" || h.IdleMinutes != 20 {
		t.Errorf("%+v", h)
	}
}

// --- host selection

// modelServer is a lai server (fake engine) whose registry has these files on its disk.
func modelServer(t *testing.T, host Host, files ...string) *httptest.Server {
	t.Helper()
	reg, _ := registryWithFiles(t, files...)
	srv, _ := startServer(t, reg, host)
	return srv
}

var strataBox = Host{Engine: "strata", GPU: "cuda", IdleMinutes: 20}

func hostsToml(def string, hosts ...[2]string) string {
	s := ""
	if def != "" {
		s = "default = \"" + def + "\"\n"
	}
	for _, h := range hosts {
		s += "[hosts." + h[0] + "]\nurl = \"" + h[1] + "\"\n"
	}
	return s
}

func TestHostSelection(t *testing.T) {
	empty := modelServer(t, strataBox)
	b := modelServer(t, strataBox, cyberShard1, cyberShard2)
	c := modelServer(t, strataBox, cyberShard1, cyberShard2)
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	t.Setenv(hostEnv, "")
	pick := func(home, flagValue, model string) (string, error) {
		h, err := modelHost(home, flagValue, model, kindChat)
		return h.Name, err
	}
	home := t.TempDir()
	setHosts(t, home, hostsToml("a", [2]string{"a", empty.URL}, [2]string{"b", b.URL}, [2]string{"c", c.URL}))

	// the default host does not have it downloaded: the first host in file order that has it
	if got, err := pick(home, "", "cyber"); err != nil || got != "b" {
		t.Errorf("first host that has it: %q %v", got, err)
	}
	// the default host has it: it wins over an earlier one in the file
	setHosts(t, home, hostsToml("c", [2]string{"a", empty.URL}, [2]string{"b", b.URL}, [2]string{"c", c.URL}))
	if got, err := pick(home, "", "cyber"); err != nil || got != "c" {
		t.Errorf("default host that has it: %q %v", got, err)
	}
	// -H wins, also over a host without the model; LAI_HOST next; -H beats LAI_HOST
	if got, _ := pick(home, "a", "cyber"); got != "a" {
		t.Errorf("-H: %q", got)
	}
	t.Setenv(hostEnv, "b")
	if got, _ := pick(home, "", "cyber"); got != "b" {
		t.Errorf("LAI_HOST: %q", got)
	}
	if got, _ := pick(home, "a", "cyber"); got != "a" {
		t.Errorf("-H over LAI_HOST: %q", got)
	}
	if got, _ := pick(home, b.URL, "cyber"); got != b.URL {
		t.Errorf("-H with an address: %q", got)
	}
	t.Setenv(hostEnv, "")

	// an offline default host is skipped
	setHosts(t, home, hostsToml("gone", [2]string{"gone", dead.URL}, [2]string{"b", b.URL}))
	if got, err := pick(home, "", "cyber"); err != nil || got != "b" {
		t.Errorf("offline default: %q %v", got, err)
	}
	// nobody has it downloaded, two could run it: the error names them and the pull command
	setHosts(t, home, hostsToml("", [2]string{"a", empty.URL}, [2]string{"gone", dead.URL}, [2]string{"e", modelServer(t, strataBox).URL}))
	_, err := pick(home, "", "cyber")
	if err == nil || !strings.Contains(err.Error(), "no host has cyber downloaded; a, e can run it: lai pull cyber -H a") {
		t.Errorf("%v", err)
	}
	// nobody can run it (qwen-image needs a Mac server's ComfyUI)
	if _, err := modelHost(home, "", "qwen-image", kindImage); err == nil || !strings.Contains(err.Error(), "no online host can run qwen-image (offline: gone)") {
		t.Errorf("%v", err)
	}
	// every host offline
	setHosts(t, home, hostsToml("", [2]string{"gone", dead.URL}, [2]string{"gone2", dead.URL}))
	if _, err := pick(home, "", "cyber"); err == nil || !strings.Contains(err.Error(), "no host answered (gone, gone2)") {
		t.Errorf("%v", err)
	}
	// no hosts.toml: the one host is local, nothing listens there in the test
	if _, err := pick(t.TempDir(), "", "cyber"); err == nil || !strings.Contains(err.Error(), "local") {
		t.Errorf("no hosts.toml: %v", err)
	}
}

func TestPickHostWarnsOncePerOfflineHostAndAsksTheDefaultFirst(t *testing.T) {
	var asked []string
	fetch := func(h HostEntry) ([]ModelInfo, error) {
		asked = append(asked, h.Name)
		if h.Name == "off" {
			return nil, offlineError{errors.New("dial")}
		}
		return []ModelInfo{{Key: "cyber", Kind: kindChat, Downloaded: h.Name != "b"}}, nil
	}
	set := HostSet{List: []HostEntry{{"a", "u1"}, {"off", "u2"}, {"b", "u3"}, {"c", "u4"}}, Default: "b", FromFile: true}
	has, canRun := modelPicker("cyber", kindChat)
	var warn bytes.Buffer
	t.Setenv(hostEnv, "")
	h, err := pickHost(set, "", "cyber", has, canRun, fetch, &warn)
	if err != nil || h.Name != "a" || !reflect.DeepEqual(asked, []string{"b", "a"}) {
		t.Errorf("%v %v asked %v", h, err, asked)
	}
	if warn.Len() != 0 {
		t.Errorf("a host that was never asked is not reported: %q", warn.String())
	}
	set.Default = "off"
	asked = nil
	h, err = pickHost(set, "", "cyber", has, canRun, fetch, &warn)
	if err != nil || h.Name != "a" || warn.String() != "lai: off: offline\n" {
		t.Errorf("%v %v %q", h, err, warn.String())
	}
}

func TestOfflineIsOneLine(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	_, err := fetchModels(HostEntry{"gpu-box", url})
	var off offlineError
	if !errors.As(err, &off) {
		t.Fatalf("nothing listening must be an offlineError, got %T %v", err, err)
	}
	if got := hostErr(HostEntry{"gpu-box", url}, err).Error(); got != "gpu-box: offline" {
		t.Errorf("%q", got)
	}
	// an answer with an error status is not offline
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 409, map[string]string{"error": "busy with qwen4"})
	}))
	defer srv.Close()
	err = call(&http.Client{}, "POST", srv.URL+"/lai/unload", nil, nil)
	if errors.As(err, &off) || hostErr(HostEntry{"x", srv.URL}, err).Error() != "x: busy with qwen4 (HTTP 409)" {
		t.Errorf("%v", err)
	}
	// a server without /lai/models is too old
	old := httptest.NewServer(http.NotFoundHandler())
	defer old.Close()
	if _, err := fetchModels(HostEntry{"old", old.URL}); err == nil || !strings.Contains(err.Error(), "too old") {
		t.Errorf("%v", err)
	}
}

func TestStatusAllHostsOneLineWhenOffline(t *testing.T) {
	up := modelServer(t, strataBox)
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	var b bytes.Buffer
	printAllStatus(&b, []HostEntry{{"gpu-box", up.URL}, {"away", dead.URL}})
	got := b.String()
	if !strings.Contains(got, "gpu-box:") || !strings.Contains(got, "state:        idle") || !strings.HasSuffix(got, "\naway: offline\n") {
		t.Errorf("%s", got)
	}
}

func TestPrintStatus(t *testing.T) {
	var b bytes.Buffer
	vram := 7000
	printStatus(&b, HostEntry{"gpu-box", "http://gpu-box:15240"}, Status{State: "idle", IdleMinutes: 20, FreeVRAMMB: &vram, Error: "engine exited"})
	for _, s := range []string{"gpu-box:      http://gpu-box:15240", "state:        idle", "idle unload:  after 20 min", "free VRAM:    7000 MB", "last error:   engine exited"} {
		if !strings.Contains(b.String(), s) {
			t.Errorf("missing %q in\n%s", s, b.String())
		}
	}
}

func TestListHosts(t *testing.T) {
	up := modelServer(t, strataBox)
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	var b bytes.Buffer
	set := HostSet{List: []HostEntry{{"gpu-box", up.URL}, {"away", dead.URL}}, Default: "away", FromFile: true}
	if err := listHosts(&b, set); err != nil {
		t.Fatal(err)
	}
	rows := strings.Split(strings.TrimSpace(b.String()), "\n")
	if len(rows) != 3 || strings.Join(strings.Fields(rows[0]), " ") != "NAME URL ONLINE LOADED DEFAULT" ||
		!strings.HasPrefix(strings.Join(strings.Fields(rows[1]), " "), "gpu-box "+up.URL+" yes -") ||
		!strings.HasSuffix(strings.Join(strings.Fields(rows[2]), " "), " no - yes") {
		t.Errorf("%s", b.String())
	}
}

func TestListenAddr(t *testing.T) {
	ts := func() (string, error) { return "100.64.1.2", nil }
	noTS := func() (string, error) { return "", errors.New("no tailscale") }
	for in, want := range map[string]string{
		"":                  "127.0.0.1:15240",
		"tailscale":         "100.64.1.2:15240",
		"0.0.0.0:15240":     "0.0.0.0:15240",
		":9000":             ":9000",
		"192.168.1.20":      "192.168.1.20:15240",
		"gpu-box.lan":       "gpu-box.lan:15240",
		"192.168.1.20:8000": "192.168.1.20:8000",
		"[::1]:15240":       "[::1]:15240",
		"::1":               "[::1]:15240",
	} {
		if got, err := listenAddr(in, ts); err != nil || got != want {
			t.Errorf("%q -> %q %v, want %q", in, got, err, want)
		}
	}
	if _, err := listenAddr("tailscale", noTS); err == nil || !strings.Contains(err.Error(), "tailnet") {
		t.Errorf("%v", err)
	}
	for _, bad := range []string{"host:0", "host:99999", "host:x", "a:b:c"} {
		if _, err := listenAddr(bad, ts); err == nil {
			t.Errorf("%q must fail", bad)
		}
	}
}
