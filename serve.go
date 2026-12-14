package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"time"
)

// runServe is `lai serve <model>`: the model as an API server on this machine (:15240).
func runServe(reg *Registry, home string, args []string) error {
	if len(args) == 0 || args[0][0] == '-' {
		return fmt.Errorf("usage: lai serve <model> [--engine E] [--ctx N] [--port N] [-- engine args]")
	}
	key := args[0]
	c, ok := reg.Chat[key]
	if !ok {
		_, err := reg.Run(key, "")
		return err
	}
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	ctx := fs.Int("ctx", c.Ctx, "context size")
	port := fs.Int("port", portChat, "port")
	engineFlag := fs.String("engine", "", "engine: "+engineList()+" (default: host.toml)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	host, err := LoadHost(home)
	if err != nil {
		return err
	}
	name, err := chooseEngine(host, *engineFlag)
	if err != nil {
		return err
	}
	run, err := reg.Run(key, name)
	if err != nil {
		return err
	}
	if *ctx > c.Ctx {
		fmt.Fprintf(os.Stderr, "lai: warning: --ctx %d is above the measured safe value %d for %s\n", *ctx, c.Ctx, key)
	}
	for _, p := range run.files() {
		if _, err := os.Stat(p); err != nil {
			return fmt.Errorf("missing %s: run lai pull %s", p, key)
		}
	}
	if err := realEnv().checkChat(*port); err != nil {
		return err
	}
	eng, _ := engineByName(name)
	if err := eng.Available(); err != nil {
		return err
	}
	cmd, err := eng.Start(run, Opts{Ctx: *ctx, Port: *port, Extra: fs.Args(), GPU: host.GPU})
	if err != nil {
		return err
	}
	if name == "strata" {
		return runStrata(home, key, *port, cmd, eng)
	}
	return runForeground(cmd)
}

// runStrata starts Strata's launcher (it returns once the server is up), then stays in the foreground
// like the other engines: Ctrl-C stops the server, and lai exits when the server goes away (lai stop).
// Staying also keeps an SSH session (and so the server, on Windows) alive.
func runStrata(home, key string, port int, cmd *exec.Cmd, eng Engine) error {
	if err := writeState(home, chatState{"strata", key}); err != nil {
		return err
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("strata launch: %w", err)
	}
	fmt.Println("lai: Strata is serving; Ctrl-C stops it")
	env := realEnv()
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-sig:
			return eng.Stop()
		case <-tick.C:
			if env.PortOwner(port) == "" {
				fmt.Println("lai: Strata server stopped")
				return nil
			}
		}
	}
}
