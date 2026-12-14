# Plan: lai as client + server everywhere (Docker style)

Status: draft for review. Replaces the Mac/PC split of PLAN-remote.md and PLAN-ux.md.

## Idea

Every machine that runs models runs `lai server` (the daemon). Every other `lai` command is a client and only
talks to servers over HTTP. The Mac is a host like the PC: to run models on it, its server runs (launchd);
otherwise it is a client only. No `--local`, no "runs on mac/pc" logic in the client.

## Hosts

`~/.config/lai/hosts.toml` (replaces `server =` in host.toml; host.toml keeps engine, gpu, idle_minutes):

```toml
default = "pc"
[hosts.pc]
url = "http://sdnspc:15240"
[hosts.mac]
url = "http://127.0.0.1:15240"
```

- `lai host ls` (name, url, online, loaded model, default), `lai host add <name> <url>`, `lai host rm <name>`,
  `lai host use <name>`. `lai setup --server` on a machine adds itself as a host named after it (mac: `mac`).
- Every command takes `-H <name>`. Without it, a model goes to: the default host if it has the model, else the
  first host (hosts.toml order) that has it, else an error listing where it could be pulled. Commands without a
  model (`status`, `unload`) go to all hosts (`status`) or the default host (`unload`).
- Host offline: skipped with one line (`pc: offline`), never a stack of errors.

## Server (same binary, same API on every host)

- Listens on 15240; engine 127.0.0.1:15241; ComfyUI 127.0.0.1:15242 (the Mac's ComfyUI moves from :8188).
  Mac default listen: 127.0.0.1 only; PC: the tailnet address (today). `--listen` overrides.
- Existing API stays: `/lai/load|unload|status|models|image`, `/v1/*` with auto-load, one GPU slot with two
  kinds, idle unload, stale-port cleanup, keep-awake (caffeinate on the Mac, SetThreadExecutionState on Windows).
- New: `POST /lai/pull {"model"}` streams progress lines (NDJSON) and runs pull.go on the server's disk;
  `GET /` serves today's prompt page (web.go) against `/lai/image`.
- Mac specifics move into the server:
  - chat: llama.cpp with today's Metal args (golden argv tests unchanged); the GPU wired-limit guard runs at load
    and fails the load with today's message (409).
  - image: qwen-image runs through the same image slot: `Image.Workflow = "qwen-image"` (today's comfy.go graph),
    ComfyUI home `~/ComfyUI` with its `.venv` (today's install), started with `--listen 127.0.0.1 --port 15242`.
  - unified memory: chat and image never run together on the Mac either (same one-slot rule).
- Model names: the server resolves a name to the variant it can run (`uncensored` → `uncensored-gsq` on strata,
  → `uncensored` on llamacpp), from the registry's engine settings; generalises today's `pc =` field.
- `GET /lai/models` reports per model: downloaded, runnable here (engine settings for this server's engine), loaded.

## Client commands after the change

| Command | Does |
|---|---|
| `lai chat <model> ["q"] [-H h]` | talk (one answer or REPL), as today |
| `lai img "prompt" [--model m] [-H h]` | image from the host that has the model; PNG to ~/Pictures/lai |
| `lai models` | one row per model, one column per host (`ready`, `downloaded`, `-`, `?` offline), OpenCode id |
| `lai status` | every host: loaded model/kind, idle timer, free memory/VRAM |
| `lai load <model> [-H h]` / `lai unload [-H h]` | warm up / free |
| `lai pull <model> [-H h]` | download on that host (progress streamed back) |
| `lai bench <model> [-H h]` | tok/s or s/image |
| `lai host ...` | see Hosts |
| `lai server [--listen a]` | the daemon (foreground; launchd / scheduled task run it) |
| `lai setup [--server] [--image] [--dry-run]` | install engines, ComfyUI, models dir; `--server`: autostart (Mac: LaunchAgent in ~/Library/LaunchAgents, no sudo; Windows: today's scheduled task) and add itself to hosts.toml |

Removed: `serve`, `image`, `stop` (→ `unload`), `list` (→ `models`), `--local`, `--pc`. The user is the only
user: no aliases.

## OpenCode

One provider per host, named after it (`mac/…`, `pc/…`), baseURL = host url + `/v1`, models = those the host
can run. `lai setup` renames the old `local` provider to `mac` (keeps user-added models in it). The Mac's
baseURL stays `http://127.0.0.1:15240/v1`, so nothing else changes for OpenCode.

## Must keep working

Chat speed and args on both machines (golden argv tests), PC image flow and its acceptance results, idle unload,
auto-load from OpenCode, WoL/shutdown untouched, Windows build, models.toml format (additions only).

## Acceptance

1. Mac: `lai setup --server` installs the LaunchAgent; after a reboot `lai host ls` shows mac and pc online.
2. `lai chat cyber "hi"` goes to the default host; `-H mac` runs it on the Mac (llama.cpp, same tok/s as
   `lai bench cyber -H mac` measured before the change).
3. `lai img "fox"` → PC (klein); `lai img "fox" --model qwen-image` → Mac; prompt page at http://127.0.0.1:15240/.
4. OpenCode `mac/qwen4-cyber` and `pc/qwen4-uncensored` both answer; idle unload on both.
5. `lai models` with the PC on and off; `lai pull zimage -H pc` streams progress.
6. Tests: host selection (default, has-model, -H, offline), hosts.toml load/save, pull streaming, Mac server
   paths with fakes (wired-limit refusal, qwen-image graph golden), OpenCode provider rename.

## Open questions

1. Host names: `mac` and `pc`, or the machines' names (`ksmbair`, `sdnspc`)? Proposed: `mac`, `pc`.
2. Mac server autostart at login (always on, holds nothing until asked) or only when a command needs it?
   Proposed: always on, like the PC.
