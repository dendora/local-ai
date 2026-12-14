// lai runs local chat (llama.cpp, Strata, Betelgeuse) and image (ComfyUI) models: every machine that has the
// hardware runs `lai server`, every other command is a client of the servers in ~/.config/lai/hosts.toml.
package main

import (
	"flag"
	"fmt"
	"os"
	"runtime"
)

const usage = `lai: run chat and image models on your own machines

use (client: talks to a server over HTTP; -H <name|url> picks the host, else $LAI_HOST, else the default host)
  lai chat <model> ["question"] [-H host]            ask one question, or talk (no question: /reset, /exit)
  lai img "prompt" [--model M --w N --h N --steps N --seed N --no-open] [-H host]
                                                     picture, saved to ~/Pictures/lai
manage
  lai models                                         every model, one column per host (ready, downloaded, -, ? offline), OpenCode ids
  lai status                                         every host: loaded model, idle timer, free memory
  lai pull <model> [-H host]                         the host downloads and verifies the files (progress streams back)
  lai load <model> [--engine E] [-H host] | lai unload [-H host]   warm up / free the GPU
  lai bench <model> [-H host]                        tok/s or s/image
  lai host ls | add <name> <url> | rm <name> | use <name>          the servers this machine talks to (hosts.toml)
  lai version [-H host]                              this client's version and each server's (also: --version, -v)
  lai update [--check] [--to vX.Y.Z] [--force] [-H host | --all]   replace lai with the latest release (a host updates itself and restarts)
server (the machine that runs the models)
  lai server [--listen tailscale|addr]               the daemon on 127.0.0.1:15240 (or the tailnet / an address); no API key
  lai setup [--dry-run]                              client: OpenCode providers for the hosts
  lai setup --server [--engine E] [--image] [--autostart [--listen addr]]   what a server needs; --autostart: start it at boot/login

examples
  lai server &                                       this machine runs models; lai host add gpu-box http://192.168.1.20:15240 for another
  lai chat cyber "explain this stack trace"          answers from the host that has cyber
  lai img "a lighthouse at dusk" -H gpu-box
`

type command struct {
	run func(reg *Registry, home string, args []string) error
}

var commands = map[string]command{
	"chat":    {runChat},
	"img":     {runImg},
	"models":  {runModels},
	"status":  {runStatus},
	"pull":    {runPull},
	"load":    {runLoad},
	"unload":  {runUnload},
	"bench":   {runBench},
	"host":    {runHost},
	"server":  {runServer},
	"setup":   {runSetup},
	"version": {runVersion},
	"update":  {runUpdate},
}

func main() {
	if len(os.Args) < 2 || os.Args[1] == "-h" || os.Args[1] == "--help" || os.Args[1] == "help" {
		fmt.Print(usage)
		return
	}
	if os.Args[1] == "--version" || os.Args[1] == "-v" {
		os.Args[1] = "version"
	}
	cmd, ok := commands[os.Args[1]]
	if !ok {
		fail(fmt.Errorf("unknown command %q\n\n%s", os.Args[1], usage))
	}
	if exe, err := os.Executable(); err == nil && runtime.GOOS == "windows" {
		cleanStaleOld(exe) // the lai.exe.old an update left behind
	}
	home, err := os.UserHomeDir()
	if err != nil {
		fail(err)
	}
	reg, err := LoadRegistry(home)
	if err != nil {
		fail(err)
	}
	if err := cmd.run(reg, home, os.Args[2:]); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "lai:", err)
	os.Exit(1)
}

// parseMixed parses flags that may come after positional arguments
// ("prompt" --w 512). It returns the positionals.
func parseMixed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}
