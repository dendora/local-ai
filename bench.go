package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

func runBench(reg *Registry, home string, args []string) error {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	engineFlag := fs.String("engine", "", "engine the server runs: "+engineList()+" (checked against the registry)")
	args, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(args) != 1 {
		return fmt.Errorf("usage: lai bench <model> [--engine E]   (the server must already run: lai serve / lai image)")
	}
	if im, ok := reg.Image[args[0]]; ok {
		if im.serverImage() {
			return fmt.Errorf("%s is made by a lai server: set server in %s (lai bench %s on the Mac), no local run", args[0], hostPath(home), args[0])
		}
		if err := macOnly("lai bench " + args[0]); err != nil {
			return err
		}
		_, secs, _, err := generate(imageOutputDir(im), "a lighthouse at dusk", im.Defaults.W, im.Defaults.H, im.Defaults.Steps, 11)
		if err != nil {
			return err
		}
		fmt.Printf("%s: %.0f s/image at %dx%d\n", args[0], secs, im.Defaults.W, im.Defaults.H)
		return nil
	}
	label := args[0]
	if _, ok := reg.Chat[args[0]]; !ok {
		_, err := reg.Run(args[0], "")
		return err
	}
	if *engineFlag != "" {
		name, err := chooseEngine(Host{}, *engineFlag)
		if err != nil {
			return err
		}
		if _, err := reg.Run(args[0], name); err != nil {
			return err
		}
		label += " (" + name + ")"
	}
	if realEnv().PortOwner(portChat) == "" {
		return fmt.Errorf("no server on :%d: start lai serve %s first", portChat, args[0])
	}
	var sum float64
	for i := 1; i <= 3; i++ {
		tps, err := benchChat(fmt.Sprintf("http://127.0.0.1:%d", portChat), "", 5*time.Minute)
		if err != nil {
			return err
		}
		fmt.Printf("run %d: %.1f tok/s\n", i, tps)
		sum += tps
	}
	fmt.Printf("%s: %.1f tok/s average\n", label, sum/3)
	return nil
}

func benchChat(base, model string, timeout time.Duration) (float64, error) {
	req := map[string]any{
		// Same workload as the measurements in PLAN.md: code prompt, thinking off.
		"messages":             []any{map[string]string{"role": "user", "content": "Write a Python function that parses an ISO 8601 date string without using datetime, with a short explanation."}},
		"max_tokens":           300,
		"reasoning_effort":     "none",
		"chat_template_kwargs": map[string]bool{"enable_thinking": false},
	}
	if model != "" {
		req["model"] = model // a lai server loads it on demand
	}
	body, _ := json.Marshal(req)
	t0 := time.Now()
	c := http.Client{Timeout: timeout}
	resp, err := c.Post(base+"/v1/chat/completions", "application/json", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		return 0, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var v struct {
		Usage   struct{ Completion_tokens int }
		Timings struct{ Predicted_per_second float64 }
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		return 0, err
	}
	if v.Timings.Predicted_per_second > 0 {
		return v.Timings.Predicted_per_second, nil
	}
	return float64(v.Usage.Completion_tokens) / time.Since(t0).Seconds(), nil
}
