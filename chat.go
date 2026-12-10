package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

// llamaArgs builds the llama-server command line (flags measured on the M2/24 GB).
func llamaArgs(c Chat, d Drafter, ctx, port int, extra []string) []string {
	args := []string{
		"-m", c.paths()[0],
		"--load-mode", "mmap", "--lazy-mode", "on", "-ot", "per_layer_token_embd=CPU",
		"-md", filepath.Join(d.Dir, d.File.LocalName()),
	}
	args = append(args, d.Args...)
	args = append(args,
		"-c", strconv.Itoa(ctx), "--jinja",
		"--temp", "1.0", "--top-p", "0.95", "--top-k", "20", "--min-p", "0",
		"--host", "127.0.0.1", "--port", strconv.Itoa(port),
	)
	return append(args, extra...)
}

func runChat(reg *Registry, home string, args []string) error {
	if len(args) == 0 || args[0][0] == '-' {
		return fmt.Errorf("usage: lai chat <model> [--ctx N] [--port N] [-- llama-server args]")
	}
	c, d, err := reg.ChatModel(args[0])
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("chat", flag.ContinueOnError)
	ctx := fs.Int("ctx", c.Ctx, "context size")
	port := fs.Int("port", portChat, "port")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *ctx > c.Ctx {
		fmt.Fprintf(os.Stderr, "lai: warning: --ctx %d is above the measured safe value %d for %s\n", *ctx, c.Ctx, args[0])
	}
	for _, p := range append(c.paths(), filepath.Join(d.Dir, d.File.LocalName())) {
		if _, err := os.Stat(p); err != nil {
			return fmt.Errorf("missing %s: run lai pull %s", p, args[0])
		}
	}
	if err := realEnv().checkChat(*port); err != nil {
		return err
	}
	bin, err := exec.LookPath("llama-server")
	if err != nil {
		return fmt.Errorf("llama-server not found: run lai setup")
	}
	return syscall.Exec(bin, append([]string{"llama-server"}, llamaArgs(c, d, *ctx, *port, fs.Args())...), os.Environ())
}
