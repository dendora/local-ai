package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// imageClientTimeout covers a queued job, a chat unload, a ComfyUI start and a cold model load.
const imageClientTimeout = 15 * time.Minute

// requestImage asks the lai server for one picture and returns the PNG and the seconds it took.
func requestImage(server string, req ImageRequest) ([]byte, float64, error) {
	body, _ := json.Marshal(req)
	t0 := time.Now()
	c := &http.Client{Timeout: imageClientTimeout}
	resp, err := c.Post(server+"/lai/image", "application/json", bytes.NewReader(body))
	if err != nil {
		return nil, 0, reach(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, 0, answerError(resp.StatusCode, data)
	}
	if !bytes.HasPrefix(data, []byte("\x89PNG")) {
		return nil, 0, fmt.Errorf("server answered without a PNG (%d bytes)", len(data))
	}
	return data, time.Since(t0).Seconds(), nil
}

// openFile shows the picture with the system viewer (replaced in tests).
var openFile = func(path string) {
	switch runtime.GOOS {
	case "darwin":
		exec.Command("open", path).Run()
	case "windows":
		exec.Command("cmd", "/c", "start", "", path).Run()
	default:
		exec.Command("xdg-open", path).Run()
	}
}

// runImg is `lai img "prompt"`: the host that has a picture model (the model named with --model) makes it;
// the PNG is saved under ~/Pictures/lai and opened.
func runImg(reg *Registry, home string, args []string) error {
	fs := flag.NewFlagSet("img", flag.ContinueOnError)
	model := fs.String("model", "", "image model (default: the host's default, "+defaultImageModel+" when it has it)")
	w := fs.Int("w", 0, "width (default: the model's)")
	h := fs.Int("h", 0, "height (default: the model's)")
	steps := fs.Int("steps", 0, "sampler steps (default: the model's)")
	seed := fs.Int64("seed", -1, "seed (default random)")
	noOpen := fs.Bool("no-open", false, "do not open the PNG")
	hf := hostFlag(fs)
	pos, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || pos[0] == "" {
		return fmt.Errorf(`give a prompt: lai img "a lighthouse at dusk" [--model M --w N --h N --steps N --seed N --no-open] [-H host]`)
	}
	if *model != "" {
		if _, ok := reg.Image[*model]; !ok {
			return fmt.Errorf("unknown image model %q (%s)", *model, strings.Join(sortedKeys(reg.Image), ", "))
		}
	}
	host, err := modelHost(home, *hf, *model, kindImage)
	if err != nil {
		return err
	}
	if *seed < 0 {
		*seed = rand.Int63n(1<<31 + 1)
	}
	png, secs, err := requestImage(host.URL, ImageRequest{Model: *model, Prompt: pos[0], W: *w, H: *h, Seed: seed, Steps: *steps})
	if err != nil {
		return hostErr(host, err)
	}
	dir := filepath.Join(home, "Pictures", "lai")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, fmt.Sprintf("%s-%d.png", time.Now().Format("20060102-150405"), *seed))
	if err := os.WriteFile(path, png, 0o644); err != nil {
		return err
	}
	fmt.Printf("%.0fs seed=%d -> %s\n", secs, *seed, path)
	if !*noOpen {
		openFile(path)
	}
	return nil
}

// benchImage times the server's picture model: three runs, the first one also loads the models.
func benchImage(host HostEntry, key string, im Image) error {
	var warm float64
	for i, seed := range []int64{1, 2, 3} {
		s := seed
		_, secs, err := requestImage(host.URL, ImageRequest{Model: key, Prompt: "a lighthouse at dusk", Seed: &s})
		if err != nil {
			return err
		}
		note := ""
		if i == 0 {
			note = " (cold, loads the models)"
		} else {
			warm += secs
		}
		fmt.Printf("run %d: %.1f s%s\n", i+1, secs, note)
	}
	fmt.Printf("%s on %s: %.1f s/image at %dx%d, %d steps (warm average)\n", key, host.Name, warm/2, im.Defaults.W, im.Defaults.H, im.Defaults.Steps)
	return nil
}
