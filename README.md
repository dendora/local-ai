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
lai models                         # every model: where it runs, downloaded here / on the PC, OpenCode id
lai pull cyber                     # download + sha256 check (also: uncensored, qwen-image)
lai chat cyber "hi"                # one answer (no question: a conversation, /reset, /exit); the PC when the model runs there, --local: this Mac
lai serve cyber                    # llama-server API on 127.0.0.1:15240 for OpenCode local/... (--ctx N, --port N, -- extra args)
lai image                          # ComfyUI on :8188 + prompt page http://127.0.0.1:8189
lai img "a lighthouse at dusk" --seed 11 --no-open   # also --w --h --steps; with a server in host.toml the PC makes it (--local: this Mac)
lai status | stop | bench cyber   # status shows this machine, then the PC
```

`make test` runs vet and the unit tests (no models needed).

## What it does

- `setup`: installs llama.cpp (brew), clones ComfyUI with a uv venv and the ComfyUI-GGUF node (plus a small patch for Qwen-Image 2.1), prints the one `sudo` command for a boot LaunchDaemon that raises the GPU memory limit (`iogpu.wired_limit_mb=19456`), and adds the chat models to OpenCode's config. Idempotent.
- `pull`: resumable downloads from Hugging Face with sha256 verification.
- `chat`: talk to a model in the terminal. It goes to the PC when `host.toml` has a server and the model runs there (`--pc` forces it), else to `127.0.0.1:15240`, starting `lai serve <model>` when none runs (`--local` forces this Mac). Reasoning is not printed unless the model gives nothing else. Server flags (`--ctx`, `--port`, `-- args`) belong to `serve`.
- `serve` / `image`: start one server and refuse if another is running or the GPU limit is too low.
- `img`: generate an image through the running ComfyUI; `bench`: tok/s or s/image.

## Engines and Windows

Chat runs on one of three engines behind the same API on `127.0.0.1:15240`: `llamacpp` (default on the Mac), `strata` and `betelgeuse` (NVIDIA/CUDA). Pick one per run with `lai serve qwen4 --engine betelgeuse` (also `lai bench`, `lai setup`), or per machine in `~/.config/lai/host.toml`:

```toml
engine = "strata"   # default engine; llamacpp on the Mac when the file is absent
gpu = "cuda"        # or "metal"
```

Per-model engine settings live in `models.toml` under `[chat.X.engines.<engine>]`; an entry without `engines` means `llamacpp` with its old arguments. Only `qwen4` has settings for all three; `cyber` has `llamacpp` and `strata`; `uncensored` is `llamacpp` and names its PC build with `pc = "uncensored-gsq"` (see Models).

On Windows (NVIDIA, build with `go build`), `lai setup` installs the chosen engine under `%LOCALAPPDATA%` without admin rights, `lai chat|serve|stop|status|models|pull|bench` work, and `lai image`, local `lai img` and the Mac's ComfyUI setup steps print "not supported on Windows yet" (the PC's pictures run through `lai server`, below). Details: [PLAN-engines.md](./PLAN-engines.md).

## Remote: `lai server` on the PC, the Mac as client

The Windows PC runs `lai server` from boot: it listens on the tailnet address only (`tailscale ip -4`, port 15240), holds no GPU memory until asked, runs the engine on 127.0.0.1:15241 and unloads after `idle_minutes` (default 20) without a request. No API key: the tailnet ACL is the gate.

- API: `GET /lai/models` (what the server can run: downloaded, loaded, engine), `POST /lai/load {"model","engine"}`, `POST /lai/unload`, `GET /lai/status`; everything under `/v1/` is proxied to the engine. A `/v1` request naming a model (registry key or OpenCode id) loads it first; another model while a request is in flight gets 409, an unknown one 404, none with nothing loaded 503.
- PC: `lai setup --server` prints one PowerShell command to run once as admin (boot task + firewall rule for the tailnet range). `lai` never elevates itself.
- Mac: put `server = "http://sdnspc:15240"` in `~/.config/lai/host.toml`; then `lai chat`, `lai load qwen4 [--engine E]`, `lai unload`, `lai status` and `lai bench qwen4` talk to the PC (`--local` runs them on the Mac). `lai setup` adds the OpenCode `pc` provider (`pc/qwen4`); `local` now points at `127.0.0.1:15240`.

Details and tests: [PLAN-remote.md](./PLAN-remote.md).

### Pictures on the PC

The PC's 8 GB card is one slot for chat or pictures. `POST /lai/image {"model","prompt","w","h","seed","steps"}` returns a PNG: an idle chat engine is unloaded first (the server waits until the GPU is free), ComfyUI starts on 127.0.0.1:15242 (never on the tailnet) and stops after `idle_minutes`; the next `/v1` request stops an idle ComfyUI and loads chat again. A chat request in flight gives the image request 409, an image job in flight gives chat 409; image jobs run one at a time.

- PC: `lai setup --image` installs ComfyUI under `%LOCALAPPDATA%\lai` (uv, Python 3.12, torch cu128, ComfyUI-GGUF; no admin), then `lai pull klein` and `lai pull zimage` (models in `~/models/image`, the text encoder is shared).
- Mac: with `server` in `host.toml`, `lai img "prompt" [--model klein|zimage] [--w --h --seed --steps --no-open]` saves the PNG to `~/Pictures/lai/<time>-<seed>.png` and opens it; `lai bench klein` reports s/image. `--local` keeps the Mac's own ComfyUI path (`lai image`, `qwen-image`).

Details and measurements: [PLAN-image-pc.md](./PLAN-image-pc.md).

## Models

Defined in [models.toml](./models.toml) (override with `~/.config/lai/models.toml`). One name per model: `lai models` shows where each runs and how to reach it (the PC columns come from the server's `GET /lai/models`; with the PC off it prints `pc: offline` and the rest):

```
MODEL       KIND   RUNS ON  HERE            PC              OPENCODE
cyber       chat   mac, pc  downloaded      downloaded      local/qwen4-cyber, pc/qwen4-cyber
qwen4       chat   pc       -               ready (loaded)  pc/qwen4 (+images)
uncensored  chat   mac, pc  downloaded      downloaded      local/qwen4-uncensored, pc/qwen4-uncensored
klein       image  pc       -               downloaded      lai img (default on pc)
qwen-image  image  mac      downloaded      -               lai img --local
zimage      image  pc       -               downloaded      lai img --model zimage
```

- `cyber`: Qwen4 35B A3B Cyber, IQ3_XXS GGUF, 64K context; Mac: llama.cpp with MTP drafter, PC: Strata
- `uncensored`: Qwen4 35B A3B Uncensored; Mac: IQ3_XXS GGUF, 32K context, MTP drafter; on the PC the name runs the GSQ-RCO build `uncensored-gsq` (`pc = ` field in models.toml; `uncensored-gsq` and `pc/qwen4-uncensored-gsq` keep working)
- `qwen4`: Qwen4 35B A3B UD-IQ4_XS, engines strata, llamacpp, betelgeuse (NVIDIA PC only, `pc_only`)
- `qwen-image`: Qwen-Image 2.1 Uncensored Omni, Q4_K_M GGUF + 4-step Turbo LoRA (the Mac's ComfyUI)
- `klein`, `zimage`: FLUX 2 Klein 4B (default) and Z-Image Turbo, pictures on the PC through lai server

`lai setup` and `lai models` count a model as "to pull" only when it runs on this machine and the files its engine there needs are missing (the PC needs no MTP drafter for cyber).

No model weights are in this repo; `lai pull` downloads them from their Hugging Face pages, and each model's own license applies.
Design notes: [PLAN.md](./PLAN.md).

## License

MIT, see [LICENSE](./LICENSE). `patches/` modifies [ComfyUI-GGUF](https://github.com/city96/ComfyUI-GGUF) (Apache-2.0).
