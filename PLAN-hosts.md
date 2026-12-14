# Plan: lai as client + server everywhere (Docker style)

Status: implemented on branch `feat/hosts` (acceptance 6 and 7 by tests and grep; 1 to 5 need real machines). Replaces the
Mac/PC split of PLAN-remote.md and PLAN-ux.md.

Deviations while implementing:
- `models.toml`: the `pc = "key"` field became `variants = { <engine> = "key" }` and `pc_only` became `needs_gpu = "cuda"`; the old
  spellings still load (`pc` = a variant for every engine but llamacpp). Whether an image model runs on a server follows its
  GPU: `home` models (qwen-image) on metal, `models` ones (klein, zimage) on cuda/cpu.
- The prompt page posts JSON to `/lai/image` and shows the returned PNG; `/gen`, `/img/<file>` and the path-traversal guard went with
  the old local ComfyUI client. ComfyUI on the Mac also gets `--disable-auto-launch`.
- `lai img` without `--model` lets the server choose (klein when it makes it, else its first picture model); without a model the host
  is the first one that has any picture model downloaded. `lai pull` without `-H` goes to the default host and pulls only the files
  that server's engine needs (no MTP drafter for Strata). `lai bench` lost `--engine` (it was ignored with a server).
- `lai models` also prints `not downloaded` (runnable there, files missing); with no host answering it prints only the offline lines.
- `lai host add` on a fresh machine writes only the host you add (the implicit `local` is not kept); the first host added is the default.
- A `server` key in host.toml is an error that names `lai host add`, not silently ignored. `gpu = "cpu"` is accepted; the Linux default
  engine is llamacpp (CUDA when `nvidia-smi` exists).
- `lai status` shows the hosts' own status (the old local port list and GPU limit are gone); a Mac server's GPU limit shows up as the
  409 on load. Stale-port cleanup now runs on Mac and Linux too (it ends only llama-server, bel-server, python or lai processes).
- `lai setup --server`: macOS writes the LaunchAgent and loads it with `launchctl`; Windows prints the admin command (`--listen tailscale`
  and the tailnet firewall rule when Tailscale is installed, else a note); Linux writes the systemd user unit and enables it.
  `--listen` is passed through. `lai setup --image` on Linux only reports what to install by hand. The OpenCode step runs where
  OpenCode is in use and asks every host for its models; an offline host is skipped.
- Old `local`/`pc` OpenCode providers are removed only when no host carries that name and they hold no models of the user's.


## Idea

Every machine that runs models runs `lai server` (the daemon). Every other `lai` command is a client and only
talks to servers over HTTP, like `docker` and `dockerd`. Nothing in the code knows about a particular setup
(no "mac"/"pc", no fixed host names, paths, tailnet or users): anyone can install it on any machine. A machine
runs models only if its owner starts `lai server` there (by hand, or `lai setup --server` for autostart);
otherwise it is a client only. No `--local`, no "runs on mac/pc" logic in the client.

## Hosts

`~/.config/lai/hosts.toml` (replaces `server =` in host.toml; host.toml keeps engine, gpu, idle_minutes for
the server side). Names are the user's own labels:

```toml
default = "gpu-box"
[hosts.gpu-box]
url = "http://192.168.1.20:15240"
```

- No hosts.toml: the one host is `local` = `http://127.0.0.1:15240` (like docker's default socket).
- `LAI_HOST=<name or url>` overrides the default for one shell, `-H <name or url>` for one command.
- `lai host ls` (name, url, online, loaded model, default), `lai host add <name> <url>`, `lai host rm <name>`,
  `lai host use <name>`. Nothing is added automatically.
- With a model: `-H` / `LAI_HOST` if given; else the default host if it has the model; else the first host
  (file order) that has it; else an error naming the hosts that could pull it. Without a model: `status` asks all
  hosts, `unload` the default.
- Host offline: one line (`gpu-box: offline`), never a stack of errors.

## Server (same binary, same API on every host)

- Listens on 127.0.0.1:15240 by default on every OS; `--listen <addr>` exposes it (e.g. `--listen tailscale`
  = this machine's tailnet IPv4, or `0.0.0.0:15240` on a trusted LAN). No API key, so exposing is the
  owner's choice and the docs say so. Engine 127.0.0.1:15241, ComfyUI 127.0.0.1:15242 (Mac ComfyUI leaves :8188).
- OS and GPU detected, not configured: macOS → llama.cpp Metal; Windows/Linux + NVIDIA → the engine in
  host.toml (strata, llamacpp, betelgeuse). Linux builds and installs like Windows where the engine has
  Linux releases; otherwise `lai setup` says what is missing.
- Existing API stays: `/lai/load|unload|status|models|image`, `/v1/*` with auto-load, one GPU slot with two
  kinds, idle unload, stale-port cleanup, keep-awake (caffeinate on the Mac, SetThreadExecutionState on Windows).
- New: `POST /lai/pull {"model"}` streams progress lines (NDJSON) and runs pull.go on the server's disk;
  `GET /` serves today's prompt page (web.go) against `/lai/image`.
- macOS specifics move into the server (only when it runs on a Mac):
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
| `lai setup [--server] [--image] [--dry-run]` | install engines, ComfyUI, models dir; `--server` (opt-in): autostart at boot/login (macOS LaunchAgent, Windows scheduled task, Linux systemd user unit), no sudo/admin from lai itself |

Removed: `serve`, `image`, `stop` (→ `unload`), `list` (→ `models`), `--local`, `--pc`. The user is the only
user: no aliases.

## OpenCode

`lai setup` writes one provider per host in hosts.toml, named after the host (`gpu-box/qwen4-cyber`), baseURL =
host url + `/v1`, models = what that host can run. User-added models and providers stay untouched; the old
`local`/`pc` providers lai wrote are replaced by the host-named ones.

## Must keep working

Chat speed and args on both machines (golden argv tests), PC image flow and its acceptance results, idle unload,
auto-load from OpenCode, WoL/shutdown untouched, Windows build, models.toml format (additions only).

## Our own setup after the change (not in the code)

PC: `lai server --listen tailscale` from its scheduled task (today). Mac: client only,
`lai host add pc http://sdnspc:15240`; `lai server` on the Mac only when wanted (`lai host add mac
http://127.0.0.1:15240` once).

## Acceptance

1. Fresh machine, no config: `lai models` says no server at 127.0.0.1:15240 and how to start one.
2. Mac as client: `lai chat cyber "hi"` → pc; `lai img "fox"` → pc (klein); `lai models`, `lai status` list pc.
3. Mac running `lai server` by hand: `lai chat cyber -H mac "hi"` uses llama.cpp Metal (same tok/s as before);
   `lai img "fox" --model qwen-image -H mac`; prompt page at http://127.0.0.1:15240/.
4. OpenCode `pc/qwen4-uncensored` answers; with a mac host, `mac/qwen4-cyber` too; idle unload on both.
5. `lai pull zimage -H pc` streams progress; PC offline: one line in `models`/`status`.
6. `grep -ri 'sdnspc\|denes\|ksmbair' *.go models.toml` finds nothing.
7. Tests: host selection (default, has-model, -H, LAI_HOST, offline, no hosts.toml), hosts.toml load/save,
   pull streaming, listen address parsing, macOS server paths with fakes (wired-limit refusal, qwen-image
   graph golden), OpenCode providers per host.
