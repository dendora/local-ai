package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestPickServer(t *testing.T) {
	withServer := Host{Server: "http://sdnspc:15240"}
	cases := []struct {
		host Host
		args []string
		want string
		rest []string
	}{
		{withServer, []string{"qwen4"}, "http://sdnspc:15240", []string{"qwen4"}},
		{withServer, []string{"qwen4", "--local"}, "", []string{"qwen4"}},
		{withServer, []string{"--local"}, "", nil},
		{Host{}, []string{"qwen4"}, "", []string{"qwen4"}},
		{withServer, []string{"qwen4", "--engine", "strata"}, "http://sdnspc:15240", []string{"qwen4", "--engine", "strata"}},
	}
	for _, c := range cases {
		got, rest := pickServer(c.host, c.args)
		if got != c.want || !reflect.DeepEqual(rest, c.rest) {
			t.Errorf("%v: %q %v, want %q %v", c.args, got, rest, c.want, c.rest)
		}
	}
}

func TestHostServerAndIdleFromToml(t *testing.T) {
	home := t.TempDir()
	if h, _ := LoadHost(home); h.Server != "" || h.IdleMinutes != 20 {
		t.Errorf("defaults %+v", h)
	}
	os.MkdirAll(filepath.Dir(hostPath(home)), 0o755)
	os.WriteFile(hostPath(home), []byte("server = \"http://sdnspc:15240/\"\nidle_minutes = 5\n"), 0o644)
	if h, err := LoadHost(home); err != nil || h.Server != "http://sdnspc:15240" || h.IdleMinutes != 5 {
		t.Errorf("%+v %v", h, err)
	}
}

// With a server in host.toml the commands go to it; --local or no server keeps them local.
func TestCommandRouting(t *testing.T) {
	srv, _, _ := newTestServer(t, nil)
	home := t.TempDir()
	reg := testRegistry(t)
	var route string
	cmd := routed(
		func(*Registry, string, []string) error { route = "local"; return nil },
		func(s string, _ *Registry, a []string) error {
			route = "remote " + s + " " + strings.Join(a, ",")
			return nil
		})
	run := func(args ...string) string {
		route = ""
		if err := cmd(reg, home, args); err != nil {
			t.Fatal(err)
		}
		return route
	}
	if got := run("x"); got != "local" {
		t.Errorf("no server: %s", got)
	}
	os.MkdirAll(filepath.Dir(hostPath(home)), 0o755)
	os.WriteFile(hostPath(home), []byte("server = \""+srv.URL+"\"\n"), 0o644)
	if got := run("x"); got != "remote "+srv.URL+" x" {
		t.Errorf("server: %s", got)
	}
	if got := run("x", "--local"); got != "local" {
		t.Errorf("--local: %s", got)
	}
	// load/unload need a server
	os.Remove(hostPath(home))
	if err := remoteOnly("load", remoteLoad)(reg, home, []string{"qwen4"}); err == nil || !strings.Contains(err.Error(), "needs a lai server") {
		t.Errorf("load without server: %v", err)
	}
	// and talk to it when set
	os.WriteFile(hostPath(home), []byte("server = \""+srv.URL+"\"\n"), 0o644)
	if err := remoteOnly("load", remoteLoad)(reg, home, []string{"qwen4", "--engine", "strata"}); err != nil {
		t.Fatal(err)
	}
	var st Status
	if err := call(srv.Client(), "GET", srv.URL+"/lai/status", nil, &st); err != nil || st.Model != "qwen4" {
		t.Errorf("%v %+v", err, st)
	}
	if err := remoteOnly("unload", remoteUnload)(reg, home, nil); err != nil {
		t.Fatal(err)
	}
	if err := remoteLoad(srv.URL, reg, []string{"nope"}); err == nil {
		t.Error("unknown model must fail before any request")
	}
}

func TestPrintStatus(t *testing.T) {
	var b bytes.Buffer
	vram := 7000
	printStatus(&b, "http://sdnspc:15240", Status{State: "idle", IdleMinutes: 20, FreeVRAMMB: &vram, Error: "engine exited"})
	for _, s := range []string{"state:        idle", "idle unload:  after 20 min", "free VRAM:    7000 MB", "last error:   engine exited"} {
		if !strings.Contains(b.String(), s) {
			t.Errorf("missing %q in\n%s", s, b.String())
		}
	}
}

func TestMergeOpencodePcProviderAndPort(t *testing.T) {
	r := testRegistry(t)
	p := filepath.Join(t.TempDir(), "opencode.json")
	os.WriteFile(p, []byte(`{"provider":{"local":{"npm":"x","options":{"baseURL":"http://127.0.0.1:8080/v1"},"models":{"mine":{}}}}}`), 0o644)
	if _, err := mergeOpencode(r, p, "http://sdnspc:15240", true); err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Provider map[string]struct {
			Options map[string]any
			Models  map[string]any
		}
	}
	b, _ := os.ReadFile(p)
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	loc, pc := cfg.Provider["local"], cfg.Provider["pc"]
	if loc.Options["baseURL"] != "http://127.0.0.1:15240/v1" || loc.Options["timeout"] != float64(600000) {
		t.Errorf("local options %v", loc.Options)
	}
	if _, ok := loc.Models["mine"]; !ok {
		t.Error("user model lost")
	}
	if pc.Options["baseURL"] != "http://sdnspc:15240/v1" || pc.Options["timeout"] != float64(600000) {
		t.Errorf("pc options %v", pc.Options)
	}
	if len(pc.Models) != 3 || pc.Models["qwen4"] == nil || pc.Models["qwen4-cyber"] == nil || pc.Models["qwen4-uncensored-gsq"] == nil {
		t.Errorf("pc models %v (qwen4, cyber and uncensored-gsq have PC engine settings)", pc.Models)
	}
	if _, ok := loc.Models["qwen4-uncensored-gsq"]; ok {
		t.Error("a Strata-only model must not be offered by the Mac's local llama.cpp")
	}
	if added, _ := mergeOpencode(r, p, "http://sdnspc:15240", true); len(added) != 0 {
		t.Errorf("second run adds %v", added)
	}
	// a user's own address and timeout stay
	os.WriteFile(p, []byte(`{"provider":{"local":{"npm":"x","options":{"baseURL":"http://elsewhere/v1","timeout":5}}}}`), 0o644)
	mergeOpencode(r, p, "", true)
	b, _ = os.ReadFile(p)
	if !strings.Contains(string(b), "http://elsewhere/v1") || !strings.Contains(string(b), `"timeout": 5`) || strings.Contains(string(b), `"pc"`) {
		t.Errorf("user options changed: %s", b)
	}
}

func TestServerAdminCommandGolden(t *testing.T) {
	want := `$a = New-ScheduledTaskAction -Execute 'C:\Users\denes\bin\lai.exe' -Argument 'server'; ` +
		`$t = New-ScheduledTaskTrigger -AtStartup; ` +
		`$p = New-ScheduledTaskPrincipal -UserId 'SDNSPC\denes' -LogonType S4U; ` +
		`$s = New-ScheduledTaskSettingsSet -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1) -ExecutionTimeLimit (New-TimeSpan -Seconds 0) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries; ` +
		`Register-ScheduledTask -TaskName 'lai server' -Action $a -Trigger $t -Principal $p -Settings $s -Force; ` +
		`Remove-NetFirewallRule -DisplayName 'lai server' -ErrorAction SilentlyContinue; ` +
		`New-NetFirewallRule -DisplayName 'lai server' -Direction Inbound -Action Allow -Protocol TCP -LocalPort 15240 -RemoteAddress 100.64.0.0/10 -Profile Any; ` +
		`Start-ScheduledTask -TaskName 'lai server'`
	if got := serverAdminCommand(`SDNSPC\denes`, `C:\Users\denes\bin\lai.exe`); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if strings.Contains(serverAdminCommand("O'Neil", `C:\a\lai.exe`), "'O'Neil'") {
		t.Error("quote not escaped")
	}
}
