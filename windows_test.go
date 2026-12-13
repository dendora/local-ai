package main

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const netstatSample = `
Active Connections

  Proto  Local Address          Foreign Address        State           PID
  TCP    0.0.0.0:135            0.0.0.0:0              LISTENING       1048
  TCP    0.0.0.0:8080           0.0.0.0:0              LISTENING       4242
  TCP    127.0.0.1:18080        0.0.0.0:0              LISTENING       777
  TCP    127.0.0.1:8188         0.0.0.0:0              LISTENING       5150
  TCP    127.0.0.1:50000        127.0.0.1:8189         ESTABLISHED     31
  TCP    [::]:8189              [::]:0                 LISTENING       6006
  TCP    [::1]:9000             [::]:0                 LISTENING       9000
`

func TestParseNetstat(t *testing.T) {
	cases := []struct {
		name string
		out  string
		port int
		want int
	}{
		{"ipv4 any", netstatSample, 8080, 4242},
		{"loopback", netstatSample, 8188, 5150},
		{"ipv6 listener", netstatSample, 8189, 6006}, // the ESTABLISHED line to :8189 is not a listener
		{"ipv6 loopback", netstatSample, 9000, 9000},
		{"suffix of a longer port is not a match", netstatSample, 8018, 0},
		{"free port", netstatSample, 8081, 0},
		{"only established", "  TCP    127.0.0.1:50000        127.0.0.1:8189         ESTABLISHED     31\r\n", 50000, 0},
		{"crlf", "  TCP    0.0.0.0:8080           0.0.0.0:0              LISTENING       12\r\n", 8080, 12},
		{"empty", "", 8080, 0},
		{"garbage pid", "  TCP    0.0.0.0:8080   0.0.0.0:0   LISTENING   x\n", 8080, 0},
	}
	for _, c := range cases {
		if got := parseNetstat(c.out, c.port); got != c.want {
			t.Errorf("%s: pid %d, want %d", c.name, got, c.want)
		}
	}
}

func TestParseTasklistAndNvidiaSmi(t *testing.T) {
	if got := parseTasklist("\"llama-server.exe\",\"4242\",\"Console\",\"1\",\"9,000 K\"\r\n"); got != "llama-server.exe" {
		t.Errorf("tasklist = %q", got)
	}
	if got := parseTasklist("INFO: No tasks are running which match the specified criteria.\r\n"); got != "" {
		t.Errorf("no task = %q", got)
	}
	if mb, err := parseNvidiaSmi("7512\r\n"); err != nil || mb != 7512 {
		t.Errorf("nvidia-smi = %d %v", mb, err)
	}
	if _, err := parseNvidiaSmi("NVIDIA-SMI has failed"); err == nil {
		t.Error("garbage must error")
	}
	if ours("LLAMA-SERVER.EXE") != true || ours("bel-server.exe") != true || ours("chrome.exe") {
		t.Error("ours() must know the Windows image names")
	}
}

func TestInstallHelpers(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	manifest := "# header\nzip\tbetelgeuse-0.10-windows-x86_64-cuda12.zip\tx\ty\tz\t" + sha + "\nother a b c d " + strings.Repeat("00", 32) + "\n"
	if got, err := manifestSHA256(manifest, "betelgeuse-0.10-windows-x86_64-cuda12.zip"); err != nil || got != sha {
		t.Errorf("manifest = %q %v", got, err)
	}
	if _, err := manifestSHA256(manifest, "nope.zip"); err == nil {
		t.Error("missing asset must error")
	}
	rel := ghRelease{Tag: "b1", Assets: []ghAsset{
		{Name: "llama-b1-bin-win-cuda-12.4-x64.zip", Digest: "sha256:" + sha},
		{Name: "llama-b1-bin-win-cpu-x64.zip"},
	}}
	a, err := rel.find("llama-b1-bin-win-cuda-12.4-x64", ".zip")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := a.sha256(); err != nil || got != sha {
		t.Errorf("digest = %q %v", got, err)
	}
	if _, err := (ghAsset{Name: "x", Digest: "sha1:abc"}).sha256(); err == nil {
		t.Error("non-sha256 digest must error")
	}
	if _, err := rel.find("cudart", ".zip"); err == nil {
		t.Error("missing asset must error")
	}
}

func makeZip(t *testing.T, files map[string]string) string {
	p := filepath.Join(t.TempDir(), "a.zip")
	f, _ := os.Create(p)
	zw := zip.NewWriter(f)
	for name, body := range files {
		w, _ := zw.Create(name)
		w.Write([]byte(body))
	}
	zw.Close()
	f.Close()
	return p
}

func TestUnzipAndNvcudaRename(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "eng")
	z := makeZip(t, map[string]string{"pkg/bin/bel-server.exe": "x", "pkg/bin/nvcuda.dll": "d", "pkg/other/nvcuda.dll": "keep"})
	if err := unzip(z, dest); err != nil {
		t.Fatal(err)
	}
	if err := renameBundledNvcuda(dest); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(dest, "pkg/bin/nvcuda.dll.bundled")) || exists(filepath.Join(dest, "pkg/bin/nvcuda.dll")) {
		t.Error("bin\\nvcuda.dll must be renamed")
	}
	if !exists(filepath.Join(dest, "pkg/other/nvcuda.dll")) {
		t.Error("only bin\\nvcuda.dll is renamed")
	}
	evil := makeZip(t, map[string]string{"../evil.txt": "x"})
	if err := unzip(evil, filepath.Join(t.TempDir(), "d")); err == nil {
		t.Error("zip-slip must be refused")
	}
}
