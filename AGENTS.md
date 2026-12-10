# AGENTS.md

`lai`: one CLI to run local uncensored chat and image models on an Apple Silicon Mac
(llama.cpp for chat, ComfyUI for images). Plan and decisions: [PLAN.md](./PLAN.md).

- Go, single binary, stdlib first (only dependency: BurntSushi/toml). `go vet` and `go test` before every commit.
- Models never go in git: `models.toml` holds URLs, checksums and run flags.
- Test on the real Mac: memory limits are the whole problem; measure tok/s and s/image after changes.
- One server at a time (24 GB unified memory); every start command must refuse when another runs.
