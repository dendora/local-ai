package main

import (
	"flag"
	"fmt"
	"os/exec"
)

func runImg(reg *Registry, home string, args []string) error {
	if err := macOnly("lai img"); err != nil {
		return err
	}
	im := reg.Image["qwen-image"]
	fs := flag.NewFlagSet("img", flag.ContinueOnError)
	w := fs.Int("w", im.Defaults.W, "width")
	h := fs.Int("h", im.Defaults.H, "height")
	steps := fs.Int("steps", im.Defaults.Steps, "sampler steps")
	seed := fs.Int64("seed", -1, "seed (default random)")
	noOpen := fs.Bool("no-open", false, "do not open the PNG")
	pos, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || pos[0] == "" {
		return fmt.Errorf(`give a prompt: lai img "a lighthouse at dusk" [--w N --h N --steps N --seed N --no-open]`)
	}
	path, secs, seed2, err := generate(imageOutputDir(im), pos[0], *w, *h, *steps, *seed)
	if err != nil {
		return err
	}
	fmt.Printf("%.0fs seed=%d -> %s\n", secs, seed2, path)
	if !*noOpen {
		exec.Command("open", path).Run()
	}
	return nil
}
