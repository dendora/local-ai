package main

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"runtime/debug"
	"text/tabwriter"
	"time"
)

// version is set at build time with -ldflags "-X main.version=v1.2.3"; empty means: read it from the
// build's VCS stamp (commit, time, dirty), which go build adds by itself inside a git checkout.
var version string

// laiVersion is this binary's version: the -X value, else "<commit>[-dirty] (<date>)", else "dev".
func laiVersion() string {
	if version != "" {
		return version
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	return vcsVersion(bi.Settings)
}

func vcsVersion(settings []debug.BuildSetting) string {
	var rev, when, dirty string
	for _, s := range settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.time":
			when = s.Value
		case "vcs.modified":
			if s.Value == "true" {
				dirty = "-dirty"
			}
		}
	}
	if rev == "" {
		return "dev"
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	if t, err := time.Parse(time.RFC3339, when); err == nil {
		return fmt.Sprintf("%s%s (%s)", rev, dirty, t.UTC().Format("2006-01-02"))
	}
	return rev + dirty
}

// runVersion is `lai version [-H host]`: this client, then the server on every host (or the one named).
func runVersion(reg *Registry, home string, args []string) error {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	h := hostFlag(fs)
	pos, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return fmt.Errorf("usage: lai version [-H host]")
	}
	set, err := LoadHosts(home)
	if err != nil {
		return err
	}
	hosts := set.List
	if one, ok, err := set.explicit(*h); err != nil {
		return err
	} else if ok {
		hosts = []HostEntry{one}
	}
	printVersions(os.Stdout, hosts, &http.Client{Timeout: 5 * time.Second})
	return nil
}

func printVersions(w io.Writer, hosts []HostEntry, c *http.Client) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	me := laiVersion()
	fmt.Fprintf(tw, "client\t%s\t%s/%s\n", me, runtime.GOOS, runtime.GOARCH)
	for _, h := range hosts {
		var st Status
		switch err := call(c, "GET", h.URL+"/lai/status", nil, &st); {
		case err != nil:
			fmt.Fprintf(tw, "%s\toffline\t%s\n", h.Name, h.URL)
		case st.Version == "":
			fmt.Fprintf(tw, "%s\tolder than lai version\t%s\n", h.Name, h.URL)
		default:
			note := h.URL
			if st.Version != me {
				note += "  (differs from this client)"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\n", h.Name, st.Version, note)
		}
	}
	tw.Flush()
}
