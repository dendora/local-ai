// lai runs local chat (llama.cpp) and image (ComfyUI) models on an Apple Silicon Mac.
package main

import (
	"flag"
	"fmt"
	"os"
)

const usage = `lai: local chat and image models

  lai chat <model> [--ctx N] [--port N] [-- llama-server args]   serve a chat model on :15240
  lai image [-- ComfyUI args]                                    ComfyUI on :8188 + prompt page on :8189
  lai img "prompt" [--model klein|zimage --w N --h N --steps N --seed N --no-open] [--local]
                                                                 picture: on the lai server (host.toml), or --local with lai image running
  lai stop                                                       stop what lai started
  lai status [--local]                                           servers, GPU limit, memory (or the lai server's state)
  lai load <model> [--engine E] | unload                         load/unload a model on the lai server (host.toml: server)
  lai server [--listen addr]                                     serve chat on the tailnet :15240 (the PC)
  lai list                                                       models, downloaded or not
  lai pull <model>                                               download and verify sha256
  lai setup [--dry-run] [--server] [--image]                     set up this machine, idempotent (--server: Windows autostart, --image: Windows ComfyUI)
  lai bench <model> [--local]                                    tok/s or s/image
`

type command struct {
	run func(reg *Registry, home string, args []string) error
}

var commands = map[string]command{
	"chat":   {runChat},
	"image":  {runImage},
	"img":    {routed(runImg, remoteImg)},
	"stop":   {runStop},
	"status": {routed(runStatus, remoteStatus)},
	"load":   {remoteOnly("load", remoteLoad)},
	"unload": {remoteOnly("unload", remoteUnload)},
	"server": {runServer},
	"list":   {runList},
	"pull":   {runPull},
	"setup":  {runSetup},
	"bench":  {routed(runBench, remoteBench)},
}

func main() {
	if len(os.Args) < 2 || os.Args[1] == "-h" || os.Args[1] == "--help" || os.Args[1] == "help" {
		fmt.Print(usage)
		return
	}
	cmd, ok := commands[os.Args[1]]
	if !ok {
		fail(fmt.Errorf("unknown command %q\n\n%s", os.Args[1], usage))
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
