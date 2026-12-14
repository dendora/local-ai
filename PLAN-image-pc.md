# Plan: image generation on the PC, sharing the GPU with chat

Status: approved; models measured 2026-12-14. Builds on PLAN-remote.md (`lai server` on the PC).

## Goal

`lai img "prompt"` on the Mac generates on Dénes's PC (RTX 4060 8 GB) through `lai server`, and the PNG lands
on the Mac. Chat and images share the one card: the server hands the GPU from one to the other by itself.
Idea from Locally Uncensored's VRAM hand-off (AGPL: idea only, no code).

## Model

Qwen-Image 2.1 (the Mac's model) wants 16–24 GB; not on 8 GB. Measured on the PC (2026-12-14, ComfyUI v0.48.0,
ComfyUI-GGUF 6ea2651, torch 2.11 cu128, 1024², warm runs; the first run of each also loads the models):

| Model (files) | Steps | s / image | Cold | VRAM peak |
|---|---|---|---|---|
| FLUX 2 Klein 4B Q8_0 GGUF (unsloth a09d5bb5) + qwen_3_4b + flux2-vae | 4 | 7.2 | 13.4 | 6.8 GB |
| Z-Image Turbo Q5_K_M GGUF (unsloth b40f712c) + qwen_3_4b + ae | 8 | 24.0 | 29.4 | 6.0 GB |

Decision: both, as two image models. `klein` is the default (3× faster, follows the light and mood of the
prompt better); `zimage` is the less filtered one. Same text encoder file (Comfy-Org qwen_3_4b.safetensors,
sha256 6c671498…): one copy. Workflows: Comfy-Org/workflow_templates `templates/image_flux2_klein_text_to_image.json`
(distilled subgraph: CFGGuider 1, Flux2Scheduler 4 steps, euler) and `benchmarks/image_z_image_turbo.json`
(lumina2 encoder, AuraFlow shift 3, res_multistep, 8 steps, cfg 1), with `UnetLoaderGGUF` for the GGUF files.
The measured API-format workflows and the bench: `testdata/image-bench.py`; the code takes them over as Go maps.

## PC: ComfyUI

- `lai setup --image` on Windows (done by hand on the PC this way, 8.5 min): uv 0.13.15 zip →
  `%LOCALAPPDATA%\lai\uv\uv.exe`; `UV_PYTHON_INSTALL_DIR=%LOCALAPPDATA%\lai\python`, `uv venv --python 3.12
  %LOCALAPPDATA%\lai\comfyui\venv`; ComfyUI v0.48.0 tag zip → `comfyui\ComfyUI`; ComfyUI-GGUF commit zip →
  `ComfyUI\custom_nodes\ComfyUI-GGUF`; `uv pip install torch torchvision torchaudio --index-url
  https://download.pytorch.org/whl/cu128`, then both requirements.txt. No admin. PowerShell 5 must not run it with
  `$ErrorActionPreference = "Stop"` (uv writes progress to stderr).
- Models in `~/models/image/{diffusion_models,text_encoders,vae}` (registry `[image.klein]`, `[image.zimage]`),
  given to ComfyUI by an `extra_model_paths.yaml`; start: `python main.py --listen 127.0.0.1 --port 15242
  --extra-model-paths-config … --output-directory … --disable-auto-launch` (up in 10–22 s).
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

1. ~~Z-Image Turbo or FLUX 2 Klein 4B~~: both, `klein` default (measured above).
2. Should the server reload the previous chat model right after an image job (warm, but takes the card again)?
   Default here: no, the next chat request loads it.
