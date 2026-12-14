package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestCheckWiredAtStart(t *testing.T) {
	limit := 8000
	wired := func() (int, error) { return limit, nil }
	var ran []string
	run := func(a ...string) error { ran = a; limit = 19456; return nil }

	var out bytes.Buffer
	checkWiredAtStart(wired, strings.NewReader("y\n"), &out, false, run)
	if ran != nil || !strings.Contains(out.String(), wiredLine) {
		t.Errorf("not interactive: warn only, never sudo: ran %v, out %q", ran, out.String())
	}
	out.Reset()
	checkWiredAtStart(wired, strings.NewReader("\n"), &out, true, run)
	if ran != nil {
		t.Errorf("default answer is no, ran %v", ran)
	}
	out.Reset()
	checkWiredAtStart(wired, strings.NewReader("y\n"), &out, true, run)
	if strings.Join(ran, " ") != wiredLine || !strings.Contains(out.String(), "now 19456 MB") {
		t.Errorf("yes runs the sysctl: ran %v, out %q", ran, out.String())
	}
	out.Reset()
	ran = nil
	checkWiredAtStart(wired, strings.NewReader("y\n"), &out, true, run)
	if ran != nil || out.Len() != 0 {
		t.Errorf("limit high enough: silent, got %q", out.String())
	}
	checkWiredAtStart(nil, nil, &out, true, run) // Windows/Linux: no guard
}
