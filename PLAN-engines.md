# Plan: swappable engines, Mac + Windows/CUDA

Status: implemented (branch feat/engines; deviations at the end). Goal: the same `lai` on the M2 Mac and on an NVIDIA Windows PC (first: an
RTX 4060 8 GB, i5-12400F, 32 GB RAM), with the engine chosen per machine or per run, the model files kept
apart from engine settings.

## Measured on the RTX 4060 PC (2026-12-13, Qwen4-35B-A3B UD-IQ4_XS, 4K ctx, 600 tokens, thinking off)

| Engine | code tok/s | Hungarian prose tok/s |
|---|---|---|
| Strata 0.2.30 (MTP on or off) | 63–66 | 70 |
| Betelgeuse 0.10 + DFlash2 | 59–72 | 38 |
| llama.cpp b13171 (`-cmoe --moe-cache-mib 3584 --moe-cache-cpu-share 0.95`) | 41–48 | 48 |

Default on CUDA: Strata. Mac stays on llama.cpp until Strata is measured there (open question 1).

## What works today (must keep working)

Everything in PLAN.md's table: `lai chat cyber|uncensored` with the same llama-server argv, `lai image`,
`lai img`, `lai stop|status|list|pull|bench|setup`, the guards (one server at a time, GPU wired limit),
OpenCode entries at :8080, model paths under `~/models` and `~/ComfyUI`. A golden test pins today's
llama-server argv for both models before anything moves.

## Design

**Engines** (`engine.go`, one file per engine): an `Engine` interface:
`Name()`, `Available() error` (binary found, version ok), `Start(m Chat, opts) (*exec.Cmd, error)`,
`Stop() error`. All three serve the OpenAI API on 127.0.0.1:8080, so `bench`, `status` and OpenCode
do not change.

- `llamacpp`: today's `llamaArgs`, plus per-model extra args from the registry (the CUDA expert-cache flags).
- `strata`: `strata launch --model-path <file1> --family <f> --model <m> --context <ctx> --vision off
  --access local --port 8080 --yes --no-tui`; stop = `strata launch --stop`. First start prepares the model
  (≈5 min for 32 GB); later starts re-check the files (≈2 min).
- `betelgeuse`: `bel-server` with llama.cpp-style args; setup renames its bundled `bin\nvcuda.dll`
  (it hides the system driver and CUDA fails with "driver version is insufficient").

**Registry** (`models.toml`): model files stay as they are; run settings move under the engine:

```toml
[chat.qwen4]
name = "Qwen4 35B A3B (UD-IQ4_XS)"
dir = "~/models/qwen4"
files = [ … two shards with sha256 … ]
ctx = 4096
[chat.qwen4.engines.strata]     family = "qwen4-35b-a3b", model = "ud-iq4_xs"
[chat.qwen4.engines.llamacpp]   args = ["-cmoe", "--moe-cache-mib", "3584", "--moe-cache-cpu-share", "0.95"]
[chat.qwen4.engines.betelgeuse] drafter = "dflash2-mxfp4", args = [ … ]
```

Old entries without `engines` mean `llamacpp` with today's args, so the current file keeps loading.

**Machine profile** (`~/.config/lai/host.toml`, written by `lai setup`): `engine = "strata"` default,
`gpu = "cuda" | "metal"`. Choose per run with `lai chat qwen4 --engine betelgeuse`.

**Platform split** (build tags): `sys_darwin.go` keeps lsof, sysctl, vm_stat, wired limit, `syscall.Exec`;
`sys_windows.go`: port owner from `netstat -ano`, free VRAM from `nvidia-smi`, free RAM from
`GlobalMemoryStatusEx`, no wired-limit guard, a child process instead of exec (Ctrl-C stops it). `lai image`
and `setup`'s ComfyUI steps stay Mac-only in this round (`lai image` on Windows: "not supported yet").

**Setup on Windows**: `lai setup` installs the chosen engine into the user's AppData (Strata's signed
installer; llama.cpp and Betelgeuse release zips with SHA-256 checked against the GitHub release), no admin.

**Using the PC from the Mac**: `lai` runs on the PC; from the Mac `ssh denes@sdnspc lai chat qwen4` keeps
the server alive while the SSH session is open (Windows sshd kills a session's processes when it ends), and
`ssh -L 8080:127.0.0.1:8080` gives OpenCode the PC's model at the same address. The tailnet ACL allows
only tcp:22 to the PC, so the tunnel is the way in. A `lai remote` wrapper is a later step.

## Edge cases

- Strata already running (from its own app): `lai chat` refuses like today, names it; `lai stop` stops
  only what lai started (`strata launch --stop` only when its launch matches a lai model).
- A fine-tune GGUF (Cyber, Uncensored) on Strata: `--model-path` accepts "your own fine-tune"; verify
  before listing it as supported.
- Engine binary updated and flags changed: `Available()` checks `--version` against a minimum.
- `lai bench` reads `timings` (llama.cpp, Betelgeuse, Strata all return it); tokens/time fallback stays.

## Acceptance

1. `go vet ./...`, `go test ./...`; `GOOS=windows GOARCH=amd64 go build` succeeds.
2. Golden argv test: `lai chat cyber` / `uncensored` on the Mac build exactly today's command.
3. Mac: `lai bench cyber` within ±10 % of today's 25–28 tok/s.
4. PC: `lai bench qwen4 --engine strata|betelgeuse|llamacpp` reproduce the table above (±10 %).
5. PC: `lai stop` leaves no engine process and frees the GPU (`nvidia-smi` < 200 MiB).

## Open questions

1. Does Strata run Qwen4 on Apple silicon, and faster than llama.cpp here? (Its docs say the Qwen3.6
   engine does not run on Apple silicon; Qwen4 is not listed either way.) Measure once on the Mac.
2. Cyber / Uncensored GGUFs on Strata on the PC: same speed as the base model?

## Implementation notes (deviations and unverified)

- Nothing was run on Windows or with a real engine: checked by `go vet`/`go build` for windows/amd64 and unit tests
  (argv for all three engines, netstat/tasklist/nvidia-smi parsing, zip extraction, release digest and manifest parsing).
- `Available()` only checks that the binary exists; the minimum-version check is not done yet.
- `qwen4` has no `opencode_id`, so Mac `lai setup` does not add it to OpenCode's config.
- llama.cpp base flags (`--load-mode mmap --lazy-mode on -ot ...`) apply only when `gpu = "metal"`; on CUDA a
  model's llamacpp args are exactly its `args` (no `-ngl`); check the measured command when benchmarking.
- Betelgeuse's `install-manifest.txt`: the sha256 is read from column 6 of the line naming the zip; the exact format was
  not seen. Strata's `install.ps1` is run as downloaded (its signature is not checked by lai).
- `lai stop` for Strata: lai records `~/.cache/lai/chat.json` when it launches Strata and runs `strata launch --stop`
  only then. Other engines are stopped by port owner (`taskkill /T /F` on Windows).
- Windows free RAM uses `GlobalMemoryStatusEx` via `syscall.NewLazyDLL`; "swap" is the page file in use.
- `lai setup` also writes `host.toml` when missing (Mac too: engine llamacpp, gpu metal). The `download` helper now sends
  `HF_TOKEN` only to huggingface.co.
- Open questions 1 and 2 and acceptance checks 3 to 5 need the real machines.

## Verified on the PC through lai (2026-12-13)

`lai setup --engine llamacpp|betelgeuse` installs into `%LOCALAPPDATA%\lai\engines` (SHA-256 checked);
`lai bench qwen4`: strata 64.2, betelgeuse 67.7 (DFlash2), llamacpp 45.7 tok/s; `lai stop` frees the GPU
and `lai chat` exits. Mac: `lai chat cyber` argv unchanged, `lai bench cyber` 24.6 tok/s.
Fixed during the PC run: llama.cpp's "latest" release has no build assets (setup scans recent releases);
`.cmd` launchers need the full path in argv; OpenCode entries are Mac-only; `setup --engine X` no longer
makes X the machine default.
