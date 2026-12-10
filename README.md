# local-ai

`lai`: run local chat (llama.cpp) and image (ComfyUI) models on an Apple Silicon Mac, one server at a time.
Plan and decisions: [PLAN.md](./PLAN.md). Models and checksums: [models.toml](./models.toml)
(override with `~/.config/lai/models.toml`).

```sh
make install                       # builds ~/.local/bin/lai
lai setup --dry-run                # what a fresh Mac would need; drop the flag to do it
lai pull cyber                     # download + sha256 check (also: uncensored, qwen-image)
lai chat cyber                     # llama-server on :8080 (--ctx N, --port N, -- extra args)
lai image                          # ComfyUI :8188 + prompt page http://127.0.0.1:8189
lai img "a lighthouse at dusk" --seed 11 --no-open
lai status | list | stop | bench cyber
```

`make test` runs vet and the unit tests (no models needed).
