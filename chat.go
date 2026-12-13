package main

import (
	"flag"
	"fmt"
	"os"
)

func runChat(reg *Registry, home string, args []string) error {
	if len(args) == 0 || args[0][0] == '-' {
		return fmt.Errorf("usage: lai chat <model> [--engine E] [--ctx N] [--port N] [-- engine args]")
	}
	key := args[0]
	c, ok := reg.Chat[key]
	if !ok {
		_, err := reg.Run(key, "")
		return err
	}
	fs := flag.NewFlagSet("chat", flag.ContinueOnError)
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
		if err := writeState(home, chatState{name, key}); err != nil {
			return err
		}
	}
	return runForeground(cmd)
}
