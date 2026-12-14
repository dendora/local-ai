package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"strings"
	"testing"
)

func TestVcsVersion(t *testing.T) {
	s := func(kv ...string) []debug.BuildSetting {
		var out []debug.BuildSetting
		for i := 0; i < len(kv); i += 2 {
			out = append(out, debug.BuildSetting{Key: kv[i], Value: kv[i+1]})
		}
		return out
	}
	cases := map[string][]debug.BuildSetting{
		"24d39da (2026-12-14)":       s("vcs.revision", "24d39da0123456789", "vcs.time", "2026-12-14T09:00:00Z", "vcs.modified", "false"),
		"24d39da-dirty (2026-12-14)": s("vcs.revision", "24d39da0123456789", "vcs.time", "2026-12-14T09:00:00Z", "vcs.modified", "true"),
		"dev":                        nil,
	}
	for want, in := range cases {
		if got := vcsVersion(in); got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
}

func TestPrintVersionsClientAndServers(t *testing.T) {
	srv, _, _ := newTestServer(t, nil) // its /lai/status carries this binary's version
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"state":"idle"}`))
	}))
	defer old.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"state":"idle","version":"v0.0.1"}`))
	}))
	defer other.Close()
	var b bytes.Buffer
	printVersions(&b, []HostEntry{{Name: "same", URL: srv.URL}, {Name: "old", URL: old.URL}, {Name: "other", URL: other.URL}, {Name: "gone", URL: "http://127.0.0.1:1"}}, srv.Client(), "")
	out := b.String()
	for _, want := range []string{"client  " + laiVersion(), "older than lai version", "v0.0.1", "(differs from this client)", "offline"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "same") && strings.Contains(line, "differs") {
			t.Errorf("same version flagged: %s", line)
		}
	}
}
