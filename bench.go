package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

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
		return 0, reach(err)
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
