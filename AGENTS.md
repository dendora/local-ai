# AGENTS.md

`lai`: one CLI to run local chat and image models on your own machines: every machine with a GPU runs `lai server`,
every other command is a client of the hosts in `~/.config/lai/hosts.toml` (llama.cpp, Strata or Betelgeuse for chat,
ComfyUI for images). Plan and decisions: [PLAN.md](./PLAN.md), current layout [PLAN-hosts.md](./PLAN-hosts.md).

- Go, single binary, stdlib first (only dependency: BurntSushi/toml). `go vet` and `go test` before every commit; also `GOOS=windows` and `GOOS=linux` builds.
- Models never go in git: `models.toml` holds URLs, checksums and run flags.
- Nothing setup-specific in code, defaults, tests or docs: no real host names, users, paths or tailnets (examples use `gpu-box`).
- Test on a real server after changes: memory limits are the whole problem; measure tok/s and s/image.
- One GPU slot per server (24 GB unified memory on a Mac): a chat engine or ComfyUI, never both; every start must refuse (409) when the slot is busy or the Mac's GPU limit is too low.
