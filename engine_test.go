package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestOldEntryMeansLlamacpp(t *testing.T) {
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, ".config", "lai"), 0o755)
	old := `[chat.old]
name = "Old"
dir = "~/m"
files = [{ url = "https://x/a.gguf", sha256 = "00" }]
ctx = 1000
drafter = "d"
[drafters.d]
dir = "~/m"
file = { url = "https://x/d.gguf", sha256 = "00" }
args = ["--spec-type", "draft-mtp"]
`
	os.WriteFile(filepath.Join(home, ".config", "lai", "models.toml"), []byte(old), 0o644)
	r, err := LoadRegistry(home)
	if err != nil {
		t.Fatal(err)
	}
	if got := sortedKeys(r.Chat["old"].Engines); !reflect.DeepEqual(got, []string{"llamacpp"}) {
		t.Fatalf("engines = %v", got)
	}
	run, err := r.Run("old", "llamacpp")
	if err != nil || !run.HasDrafter {
		t.Fatalf("old drafter lost: %v", err)
	}
	want := []string{"-m", home + "/m/a.gguf", "-md", home + "/m/d.gguf", "--spec-type", "draft-mtp", "-c", "1000", "--jinja",
		"--temp", "1.0", "--top-p", "0.95", "--top-k", "20", "--min-p", "0", "--host", "127.0.0.1", "--port", "15240"}
	if got := (llamacpp{}).Args(run, Opts{Ctx: 1000, Port: 15240, GPU: "cuda"}); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
	if _, err := r.Run("old", "strata"); err == nil || !strings.Contains(err.Error(), "no settings for engine") {
		t.Errorf("old entry must not run on strata: %v", err)
	}
	// the shipped fine-tunes stay llamacpp-only
	if _, err := testRegistry(t).Run("cyber", "betelgeuse"); err == nil {
		t.Error("cyber must be llamacpp only")
	}
}

func TestQwen4EngineArgs(t *testing.T) {
	home := t.TempDir()
	r, _ := LoadRegistry(home)
	dir := home + "/models/qwen4/"
	first := dir + "Qwen4-35B-A3B-UD-IQ4_XS-00001-of-00002.gguf"
	o := Opts{Ctx: 4096, Port: 15240, GPU: "cuda"}
	tail := strings.Fields("-c 4096 --jinja --temp 1.0 --top-p 0.95 --top-k 20 --min-p 0 --host 127.0.0.1 --port 15240")
	moe := strings.Fields("-cmoe --moe-cache-mib 3584 --moe-cache-cpu-share 0.95")
	cases := map[string][]string{
		"llamacpp": append(append([]string{"-m", first, "-ngl", "99", "-fa", "on"}, moe...), tail...),
		"strata":   strings.Fields("launch --model-path " + first + " --family qwen4-35b-a3b --model ud-iq4_xs --context 4096 --vision off --access local --port 15240 --yes --no-tui"),
		"betelgeuse": append(append(append([]string{"-m", first, "-md", dir + "Qwen4-35B-A3B-DFlash2-MXFP4.gguf"},
			strings.Fields("--spec-type draft-dflash2 -ngld 99 -ctkd bf16 -ctvd bf16 --spec-draft-n-ubatch 64 --spec-draft-n-max 7 --spec-draft-n-min 1 --spec-draft-p-min 0 --spec-draft-adaptive --spec-verify batched -ngl 99 -fa on")...),
			moe...), tail...),
	}
	for name, want := range cases {
		run, err := r.Run("qwen4", name)
		if err != nil {
			t.Fatal(err)
		}
		e, _ := engineByName(name)
		if got := e.Args(run, o); !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %q\nwant %q", name, got, want)
		}
	}
	run, _ := r.Run("qwen4", "llamacpp")
	if got := (llamacpp{}).Args(run, Opts{Ctx: 4096, Port: 9, Extra: []string{"-x"}, GPU: "cuda"}); got[len(got)-1] != "-x" {
		t.Errorf("extra args must come last: %q", got)
	}
}

func TestHostDefaultAndEngineOverride(t *testing.T) {
	home := t.TempDir()
	h, err := LoadHost(home)
	if err != nil || h != defaultHost() {
		t.Fatalf("no file must give defaults: %v %v", h, err)
	}
	if err := (Host{Engine: "betelgeuse", GPU: "cuda"}).WriteIfMissing(home); err != nil {
		t.Fatal(err)
	}
	(Host{Engine: "strata", GPU: "metal"}).WriteIfMissing(home) // must not overwrite
	h, err = LoadHost(home)
	if err != nil || h.Engine != "betelgeuse" || h.GPU != "cuda" {
		t.Fatalf("host = %+v, %v", h, err)
	}
	if e, _ := chooseEngine(h, ""); e != "betelgeuse" {
		t.Errorf("default = %s", e)
	}
	if e, _ := chooseEngine(h, "llamacpp"); e != "llamacpp" {
		t.Errorf("--engine must win, got %s", e)
	}
	if _, err := chooseEngine(h, "vllm"); err == nil {
		t.Error("unknown engine must fail")
	}
	os.WriteFile(hostPath(home), []byte("engine = \"vllm\"\n"), 0o644)
	if _, err := LoadHost(home); err == nil {
		t.Error("bad host.toml engine must fail")
	}
	os.WriteFile(hostPath(home), []byte("gpu = \"cuda\"\n"), 0o644) // partial file: engine from defaults
	if h, err := LoadHost(home); err != nil || h.GPU != "cuda" || h.Engine == "" {
		t.Errorf("partial host.toml: %+v %v", h, err)
	}
}

// Strata knows a model by its file names: lai hardlinks the files under those names in <dir>/.strata.
func TestStrataNamesHardlinks(t *testing.T) {
	dir := t.TempDir()
	c := Chat{Dir: dir, Files: []File{{URL: "https://x/Cyber-1.gguf"}, {URL: "https://x/Cyber-2.gguf"}}}
	for _, p := range c.paths() {
		os.WriteFile(p, []byte(p), 0o644)
	}
	r := Run{Key: "cyber", Chat: c, Cfg: EngineCfg{Family: "f", Model: "m", Names: []string{"Base-1.gguf", "Base-2.gguf"}}}
	if got := (strata{}).Args(r, Opts{Ctx: 4096, Port: 15241})[2]; got != filepath.Join(dir, ".strata", "Base-1.gguf") {
		t.Errorf("--model-path %s", got)
	}
	for i := 0; i < 2; i++ { // second run keeps the links
		if err := linkStrataNames(r); err != nil {
			t.Fatal(err)
		}
	}
	for i, n := range r.Cfg.Names {
		a, _ := os.Stat(c.paths()[i])
		b, err := os.Stat(filepath.Join(dir, ".strata", n))
		if err != nil || !os.SameFile(a, b) {
			t.Errorf("%s is not a hardlink of %s: %v", n, c.paths()[i], err)
		}
	}
	r.Cfg.Names = r.Cfg.Names[:1]
	if err := linkStrataNames(r); err == nil {
		t.Error("names/files count mismatch must fail")
	}
}

// cyber keeps today's llama.cpp run on the Mac next to its new strata settings.
func TestCyberKeepsLlamacppWithStrata(t *testing.T) {
	r, err := LoadRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []string{"llamacpp", "strata"} {
		if _, err := r.Run("cyber", e); err != nil {
			t.Error(err)
		}
	}
	if run, _ := r.Run("cyber", "llamacpp"); !run.HasDrafter {
		t.Error("cyber on llamacpp lost its MTP drafter")
	}
}

func TestStrataVisionSwitch(t *testing.T) {
	r := Run{Chat: Chat{Dir: "/m", Files: []File{{URL: "https://x/a.gguf"}}}, Cfg: EngineCfg{Family: "f", Model: "m"}}
	has := func(args []string, v string) bool {
		for i := range args {
			if args[i] == "--vision" && i+1 < len(args) && args[i+1] == v {
				return true
			}
		}
		return false
	}
	if a := (strata{}).Args(r, Opts{Ctx: 1, Port: 1}); !has(a, "off") {
		t.Errorf("default must be --vision off: %v", a)
	}
	r.Cfg.Vision = true
	if a := (strata{}).Args(r, Opts{Ctx: 1, Port: 1}); !has(a, "on") {
		t.Errorf("vision = true must be --vision on: %v", a)
	}
}
