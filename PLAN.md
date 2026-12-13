# Plan: `lai`, a local AI CLI

Status: implemented (see README for usage). Replaces the hand-made scripts from the first setup
(`~/.local/bin/qwen4-serve`, `comfyui-serve`, `qimg`, `~/ComfyUI/user/scripts/qimg.py`).

## Goal

One command for everything the Mac runs locally: start/stop a chat or image server, generate an image,
download a model with checksum check, and rebuild the whole setup on a fresh Mac.

## What works today (must keep working)

| Today | After |
|---|---|
| `qwen4-serve cyber` / `uncensored`: llama.cpp on :8080, MTP drafter, Qwen sampling, ctx 64K / 32K | `lai chat cyber` / `lai chat uncensored` |
| `comfyui-serve`: ComfyUI :8188 + prompt page :8189 | `lai image` |
| `qimg "prompt" [--w --h --seed --no-open]`, `qimg --web` | `lai img "prompt" [...]`, page started by `lai image` |
| Each launcher refuses while the other server runs; `qwen4-serve` refuses if GPU limit < 19000 MB | Same checks, in one place |
| OpenCode models `local/qwen4-cyber`, `local/qwen4-uncensored` at :15240 (was :8080, see PLAN-remote.md) | Unchanged; `lai setup` writes them |
| Boot LaunchDaemon sets `iogpu.wired_limit_mb=19456` | Unchanged; `lai setup` installs it (one sudo) |
| Model files in `~/models/…` and `~/ComfyUI/models/…` | Same paths, no re-download |

The old commands become one-line wrappers around `lai` until you say to remove them.

## Files

Go, one binary. Stdlib only, plus `github.com/BurntSushi/toml` for the registry.
Go over Rust/Zig: the job is processes, HTTP, downloads and a small web page, all in Go's stdlib;
Rust adds weight without benefit here, Zig's stdlib is thin for HTTP/TOML.

```
main.go             # command dispatch (stdlib flag, one subcommand per file)
chat.go image.go img.go pull.go setup.go status.go bench.go
guards.go           # port owner (lsof), GPU limit (sysctl), memory/swap checks
models.toml         # model registry (below), embedded with go:embed; ~/.config/lai/models.toml overrides
web/index.html      # prompt page, embedded
patches/            # ComfyUI-GGUF qwen_image21 arch patch, applied idempotently by setup
*_test.go           # registry parsing, arg building, guards (no models needed)
```

`make install` → `go build -o ~/.local/bin/lai`.

## models.toml

```toml
[chat.cyber]
name = "Qwen4 35B A3B Cyber (GSQ-RCO IQ3_XXS)"
dir = "~/models/qwen4-cyber"
files = [{ url = "https://huggingface.co/…/…-00001-of-00002.gguf", sha256 = "…" }, { url = "…-00002-of-00002.gguf", sha256 = "…" }]
ctx = 65536
drafter = "mtp-q4"            # key into [drafters]
opencode_id = "qwen4-cyber"

[chat.uncensored]   # same shape, ctx = 32768

[drafters.mtp-q4]
file = { url = "…/mtp-Qwen4-35B-A3B-Uncensored-Q4_K_M.gguf", sha256 = "…" }
args = ["--spec-type", "draft-mtp", "--spec-draft-n-max", "2"]

[image.qwen-image]
files = [ { url, sha256, dest = "diffusion_models/…" }, { … loras/… }, { … text_encoders/… }, { … vae/… } ]
defaults = { w = 768, h = 768, steps = 4 }
```

Shared llama-server args (engram on SSD, sampling) live in the script, not repeated per model.

## Commands

| Command | Does |
|---|---|
| `lai chat <model> [-- extra args]` | guards → `syscall.Exec` llama-server in the foreground (Ctrl-C stops) |
| `lai image` | guards → ComfyUI + prompt page; Ctrl-C stops both |
| `lai img "prompt" [--w --h --seed --steps --no-open]` | generate via running ComfyUI, open the PNG |
| `lai stop` | stop whatever lai started (by port owner on :8080 / :8188 / :8189) |
| `lai status` | what runs, which model, GPU limit, free memory, swap used |
| `lai list` | models in the registry, downloaded or not, disk size |
| `lai pull <model>` | resumable download + sha256 check; never overwrites a verified file |
| `lai setup` | brew llama.cpp, ComfyUI clone + uv venv + GGUF node + patch, LaunchDaemon, OpenCode entries; idempotent, prints each step |
| `lai bench <model>` | tok/s (3 runs) or s/image, for comparing after updates |

## Edge cases

- Port busy by a non-lai process: say who (`lsof`), don't kill it.
- Context too large: before start, warn if `ctx` exceeds the measured safe value for that model (64K Cyber, 32K Uncensored); `--ctx` overrides.
- GPU limit reset (daemon missing): refuse with the exact `sudo sysctl` line.
- `pull` interrupted: resume with `curl -C -` semantics; checksum mismatch deletes the partial file and says so.
- ComfyUI-GGUF updated upstream: setup re-applies the patch only if `qwen_image21` is still missing.
- llama.cpp too old for Qwen4 (`--lazy-mode` missing): setup says `brew upgrade llama.cpp`.

## Acceptance checks

1. `go vet ./... && go test ./...` pass; `lai --help` lists every command.
2. `lai chat cyber` → `curl :8080/health` ok; `lai bench cyber` ≥ 23 tok/s.
3. `lai image` + `lai img "a lighthouse at dusk" --seed 11` → PNG in `~/ComfyUI/output`, ≤ 200 s at 768.
4. With chat running, `lai image` refuses (and vice versa); `lai stop` frees both ports.
5. `lai pull cyber` on the existing files: verifies, downloads nothing.
6. Old commands still work through the wrappers.

## Out of scope (for now)

Model search/recommendation, auto-download of new quants, remote access from other devices, Windows/Linux.
