// lai runs local chat (llama.cpp) and image (ComfyUI) models on an Apple Silicon Mac.
package main

import (
	"flag"
	"fmt"
	"os"
)

const usage = `lai: local chat and image models

use
  lai chat <model> ["question"] [--pc | --local]     ask one question, or talk (no question: /reset, /exit)
  lai img "prompt" [--model klein|zimage --w N --h N --steps N --seed N --no-open] [--local]
                                                     picture: the PC makes it (host.toml server), or --local
manage
  lai models                                         every model: where it runs, downloaded here / on the PC, OpenCode id (also: list)
  lai pull <model>                                   download and verify sha256 (on this machine; on the PC run it there)
  lai load <model> [--engine E] | unload             warm up / free the model on the PC (OpenCode pc/... loads it on its first request)
  lai bench <model> [--local]                        tok/s or s/image
  lai status [--local]                               this machine, then the PC: what is loaded, idle timer, free memory
  lai stop                                           stop what lai started on this machine
machines
  lai serve <model> [--ctx N] [--port N] [-- llama-server args]   API server on :15240 for OpenCode local/...
  lai image [-- ComfyUI args]                        ComfyUI on :8188 + prompt page on :8189 (Mac)
  lai server [--listen addr]                         serve chat and pictures on the tailnet :15240 (the PC)
  lai setup [--dry-run] [--server] [--image]         set up this machine, idempotent (--server: Windows autostart, --image: Windows ComfyUI)

examples
  lai chat cyber "explain this stack trace"          answers from the PC when cyber runs there, else from the Mac
  lai chat uncensored --local                        a conversation with the Mac's own model
  lai img "a lighthouse at dusk"                     picture from the PC
`

type command struct {
	run func(reg *Registry, home string, args []string) error
}

var commands = map[string]command{
	"chat":   {runChat},
	"serve":  {runServe},
	"models": {runModels},
	"image":  {runImage},
	"img":    {routed(runImg, remoteImg)},
	"stop":   {runStop},
	"status": {runStatusBoth},
	"load":   {remoteOnly("load", remoteLoad)},
	"unload": {remoteOnly("unload", remoteUnload)},
	"server": {runServer},
	"list":   {runModels},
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
