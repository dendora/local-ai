# local-ai

`lai` is one CLI to run local chat (llama.cpp) and image (ComfyUI) models on an Apple Silicon Mac, one server at a time.

## Requirements

- Apple Silicon Mac, 24 GB unified memory or more (flags and limits are tuned for 24 GB)
- macOS 14 or later (tested on macOS 27)
- Go 1.27+, Homebrew, git and [uv](https://github.com/astral-sh/uv)
- Disk: about 39 GB (cyber), 29 GB (uncensored), 12 GB (qwen-image)

## Quick start

```sh
make install                       # builds ~/.local/bin/lai
lai setup --dry-run                # what this Mac still needs; drop the flag to do it
lai pull cyber                     # download + sha256 check (also: uncensored, qwen-image)
lai chat cyber                     # llama-server on 127.0.0.1:15240 (--ctx N, --port N, -- extra args)
lai image                          # ComfyUI on :8188 + prompt page http://127.0.0.1:8189
lai img "a lighthouse at dusk" --seed 11 --no-open   # also --w --h --steps
lai status | list | stop | bench cyber
```

`make test` runs vet and the unit tests (no models needed).

## What it does

- `setup`: installs llama.cpp (brew), clones ComfyUI with a uv venv and the ComfyUI-GGUF node (plus a small patch for Qwen-Image 2.1), prints the one `sudo` command for a boot LaunchDaemon that raises the GPU memory limit (`iogpu.wired_limit_mb=19456`), and adds the chat models to OpenCode's config. Idempotent.
- `pull`: resumable downloads from Hugging Face with sha256 verification.
- `chat` / `image`: start one server and refuse if another is running or the GPU limit is too low.
- `img`: generate an image through the running ComfyUI; `bench`: tok/s or s/image.

## Engines and Windows

Chat runs on one of three engines behind the same API on `127.0.0.1:15240`: `llamacpp` (default on the Mac), `strata` and `betelgeuse` (NVIDIA/CUDA). Pick one per run with `lai chat qwen4 --engine betelgeuse` (also `lai bench`, `lai setup`), or per machine in `~/.config/lai/host.toml`:

```toml
engine = "strata"   # default engine; llamacpp on the Mac when the file is absent
gpu = "cuda"        # or "metal"
```

Per-model engine settings live in `models.toml` under `[chat.X.engines.<engine>]`; an entry without `engines` means `llamacpp` with its old arguments. Only `qwen4` has settings for all three; `cyber` and `uncensored` are `llamacpp` only.

On Windows (NVIDIA, build with `go build`), `lai setup` installs the chosen engine under `%LOCALAPPDATA%` without admin rights, `lai chat|stop|status|list|pull|bench` work, and `lai image`, `lai img` and the ComfyUI setup steps print "not supported on Windows yet". Details: [PLAN-engines.md](./PLAN-engines.md).

## Models

Defined in [models.toml](./models.toml) (override with `~/.config/lai/models.toml`):

| Key | Model |
|---|---|
| `cyber` | Qwen4 35B A3B Cyber, IQ3_XXS GGUF, 64K context, MTP drafter |
| `uncensored` | Qwen4 35B A3B Uncensored, IQ3_XXS GGUF, 32K context, MTP drafter |
| `qwen4` | Qwen4 35B A3B UD-IQ4_XS, 4K context, engines: strata, llamacpp, betelgeuse (NVIDIA PC) |
| `qwen-image` | Qwen-Image 2.1 Uncensored Omni, Q4_K_M GGUF + 4-step Turbo LoRA |

No model weights are in this repo; `lai pull` downloads them from their Hugging Face pages, and each model's own license applies.
Design notes: [PLAN.md](./PLAN.md).

## License

MIT, see [LICENSE](./LICENSE). `patches/` modifies [ComfyUI-GGUF](https://github.com/city96/ComfyUI-GGUF) (Apache-2.0).
