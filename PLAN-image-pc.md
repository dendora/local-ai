# Plan: image generation on the PC, sharing the GPU with chat

Status: draft for review. Builds on PLAN-remote.md (`lai server` on the PC).

## Goal

`lai img "prompt"` on the Mac generates on Dénes's PC (RTX 4060 8 GB) through `lai server`, and the PNG lands
on the Mac. Chat and images share the one card: the server hands the GPU from one to the other by itself.
Idea from Locally Uncensored's VRAM hand-off (AGPL: idea only, no code).

## Model

Qwen-Image 2.1 (the Mac's model) wants 16–24 GB; not on 8 GB. Candidates, measured on the PC before choosing:

| Model | Why | Check |
|---|---|---|
| Z-Image Turbo (GGUF Q4/Q5 + its text encoder) | unfiltered, 8 steps | s/image at 1024², VRAM peak, RAM use |
| FLUX 2 Klein 4B (GGUF Q8) | fast, fits 8 GB | same |

Pick the one with acceptable quality and < 60 s per 1024² image; pin files by HF commit + sha256 like the rest.

## PC: ComfyUI

- `lai setup --image` on Windows: `uv` (standalone exe, user install) → Python 3.12 venv in `%LOCALAPPDATA%\lai\comfyui`,
  ComfyUI pinned to a release tag, ComfyUI-GGUF node, torch CUDA 12.x wheels. No admin.
- ComfyUI listens on 127.0.0.1:15242 only; never reachable from the tailnet directly.

## `lai server`: one GPU slot, two kinds of work

The state machine gets a second kind: `chat` (engine on :15241) or `image` (ComfyUI on :15242); at most one runs.

- `POST /lai/image {"model", "prompt", "w", "h", "seed", "steps"}` → PNG bytes.
  - Chat engine loaded and idle → unload it (wait until the GPU is actually free: `nvidia-smi` used < 500 MiB),
    start ComfyUI if needed, run the workflow, return the PNG. The chat model is not reloaded on its own; the next
    `/v1` request auto-loads it (≈ 45–70 s), like today.
  - Chat request in flight → 409 `busy with <model>`; image jobs queue one at a time (mutex), never two at once.
- `/v1` request while ComfyUI holds the card: idle ComfyUI is stopped, chat loads; ComfyUI busy → 409.
- Idle: ComfyUI stops after `idle_minutes` like a chat engine. Keep-awake while either runs.
- Status shows which kind is loaded.

## Mac

- `lai img "prompt" [--w --h --seed --steps --no-open]`: with `server` set, POSTs to the PC, saves the PNG under
  `~/Pictures/lai/` and opens it; `--local` keeps today's local ComfyUI path. The prompt page (`lai image`) stays local.

## Must keep working

Everything on the Mac (`lai image`, `lai img --local`, chat on 15240), the PC chat flow (auto-load, idle unload,
64K Strata), `lai stop` on either machine.

## Acceptance

1. Tests: slot state machine with both kinds (chat → image hand-off, image → chat, 409s, one job at a time, idle).
2. PC: `lai img "a red fox in snow"` from the Mac: PNG on the Mac; time and VRAM peak recorded in this file.
3. Chat loaded on the PC, then `lai img`: chat unloaded first, image made, next OpenCode request reloads chat.
4. During a running image job, a chat request gets 409; after it, chat works.
5. No ComfyUI port reachable from the tailnet.

## Open questions

1. Z-Image Turbo or FLUX 2 Klein 4B (decided by the measurement above)?
2. Should the server reload the previous chat model right after an image job (warm, but takes the card again)?
   Default here: no, the next chat request loads it.
