# local-ai

`lai` runs local chat and image models on your own machines and talks to them from any other. Docker style: every machine that has the hardware runs `lai server` (the daemon); every other `lai` command is a client that only speaks HTTP to the servers in `~/.config/lai/hosts.toml`. A machine without a GPU is a client only. Chat runs on llama.cpp, Strata or Betelgeuse, pictures on ComfyUI, one model on the GPU at a time.

## Requirements

- Client: any machine with the `lai` binary: a release download (below) or, with Go 1.27+, `make install` (puts it in `~/.local/bin`).
- Server: a Mac with Apple Silicon and 24 GB or more (flags and limits are tuned for 24 GB), or a Windows or Linux machine with an NVIDIA card. Disk: about 39 GB (cyber), 29 GB (uncensored), 32 GB (qwen4), 12 GB (qwen-image), 25 GB (klein, zimage).
- macOS server: Homebrew, git and [uv](https://github.com/astral-sh/uv). Windows server: nothing, `lai setup` installs per user, no admin. Linux server: you install the engine and ComfyUI yourself, `lai setup` tells you what is missing.

## Install

Download the binary for your OS from the [latest release](https://github.com/dendora/local-ai/releases/latest) (`lai_darwin_arm64`, `lai_darwin_amd64`, `lai_linux_amd64`, `lai_linux_arm64`, `lai_windows_amd64.exe`) and check it against `checksums.txt`:

```sh
curl -fLo lai https://github.com/dendora/local-ai/releases/latest/download/lai_darwin_arm64   # your OS and arch
chmod +x lai && mv lai ~/.local/bin/
lai version
```

### Update

```sh
lai update --check           # this client: current -> latest, nothing installed
lai update                   # replace this binary with the latest release (sha256 checked against checksums.txt)
lai update -H gpu-box        # the server updates itself and restarts; prints gpu-box: v0.1.0 → v0.2.0 once it is back
lai update --all             # this client, then every host, one line each
lai update --to v0.1.0       # a specific release, also an older one
```

A build from source (no release version) is replaced only with `--force`. A server refuses (409) while a request, picture, load or download is running: retry later. After the swap it unloads the model, stops ComfyUI and restarts: under the LaunchAgent or systemd unit `lai setup --server --autostart` writes (`LAI_SUPERVISED=1`) it exits with code 75 and the supervisor starts the new binary; otherwise (Windows scheduled task, by hand) it starts the new binary itself, detached, with the same arguments. A server older than this feature has no `/lai/update`: install the new binary there once by hand. A Mac or Linux server set up before this needs `lai setup --server --autostart` once (rewrites the LaunchAgent/unit with `LAI_SUPERVISED=1`) before its first `lai update -H`.

## Quick start

On the machine that runs the models:

```sh
lai setup --server --dry-run # what this machine needs to run models; drop --dry-run to do it (idempotent)
lai server                   # the daemon on 127.0.0.1:15240, in the foreground (lai setup --server --autostart: start it at boot/login)
```

On any machine (the same one, or another):

```sh
lai models                   # every model, one column per host: ready, downloaded, not downloaded, - (cannot run there), ? (offline)
lai pull cyber               # the host downloads and verifies the files on its own disk; progress streams back
lai chat cyber "hi"          # one answer; without a question a conversation (/reset, /exit)
lai img "a lighthouse at dusk" --seed 11 --no-open     # PNG saved to ~/Pictures/lai (also --model --w --h --steps)
lai status                   # every host: loaded model, idle timer, free memory
lai bench cyber              # tok/s (or s/image for a picture model)
```

`make test` runs vet and the unit tests (no models needed).

## Hosts

Without any config the one host is `local`, `http://127.0.0.1:15240`: the server on this machine. To use a server on another machine, give it a name:

```sh
lai host add gpu-box http://192.168.1.20:15240
lai host ls                  # name, url, online, loaded model, default
lai version                  # this client and every server (commit and date; -H for one host)
lai host use gpu-box         # the default host; also: lai host rm <name>
```

`~/.config/lai/hosts.toml` (names are your own labels; nothing is added automatically, and `host add` on a fresh machine lists only what you add, so add `local` too if this machine also runs a server):

```toml
default = "gpu-box"
[hosts.gpu-box]
url = "http://192.168.1.20:15240"
[hosts.local]
url = "http://127.0.0.1:15240"
```

Which host a command talks to: `-H <name|url>` on the command, else `LAI_HOST=<name|url>`. Otherwise, for a command about a model (`chat`, `img`, `load`, `bench`): the default host if it has the model (runs it and has it downloaded), else the first host in file order that has it, else an error naming the hosts that could pull it. `pull`, `unload` and `lai img` without `--model` go to the default host / the first host with a picture model; `status`, `models` and `host ls` ask every host. A host that does not answer is one line (`gpu-box: offline`).

## Server

`lai server [--listen tailscale|addr]` is the same binary and API on every OS: it holds no GPU memory until asked, loads a model when a request names it, runs the engine on 127.0.0.1:15241 and unloads after `idle_minutes` (default 20) without a request. It keeps the machine awake while a model is loaded (caffeinate, SetThreadExecutionState, systemd-inhibit).

- API: `GET /lai/models` (what this server can run: downloaded, loaded), `POST /lai/load {"model","engine"}`, `POST /lai/unload`, `GET /lai/status`, `POST /lai/pull {"model"}` (NDJSON progress), `POST /lai/update {"to","force"}` (replace this binary with a release, then restart; 409 while busy), `POST /lai/image {"model","prompt","w","h","seed","steps"}` (PNG), `GET /` (a prompt page for pictures); everything under `/v1/` is the engine's OpenAI API. A `/v1` request naming a model (registry key or OpenCode id) loads it first; another model while a request is in flight gets 409, an unknown one 404, none with nothing loaded 503.
- Listening: `127.0.0.1:15240` by default. `--listen tailscale` is this machine's tailnet IPv4, `--listen 0.0.0.0:15240` (or any address) exposes it on a LAN. Without `--listen`, `listen = "..."` in `~/.config/lai/host.toml` is used (same values), so an autostarted server can change without editing its task.
- Autostart is opt-in: `lai setup --server --autostart [--listen ...]` writes a macOS LaunchAgent (`~/Library/LaunchAgents`) or a Linux systemd user unit, no sudo; on Windows it prints one PowerShell command to run once as admin (scheduled task, plus a firewall rule for the tailnet range when the server listens on it). `lai` never elevates itself.
- The server's own settings are in `~/.config/lai/host.toml` (written by `lai setup --server`; the OS and GPU are detected):

```toml
engine = "llamacpp"   # default chat engine: llamacpp (macOS, Linux), strata (Windows), betelgeuse
gpu = "metal"         # metal, cuda or cpu
idle_minutes = 20
```

### Security

There is no API key. Anyone who can reach the port can load models, fill the disk with `pull` and use the GPU. Keep the default `127.0.0.1`, or expose the server only on a network you trust: a tailnet with an ACL, a private LAN behind a firewall. Never forward the port to the internet.

### What runs where

The server decides from its engine and GPU, not from a machine kind. `lai models` shows the result per host.

- macOS (Metal): `lai server` warns at start when the GPU memory limit is too low and, from a terminal, offers to run the `sudo sysctl` (sudo asks for the password). llama.cpp with the flags measured on a 24 GB Mac (`--load-mode mmap --lazy-mode on ...`). A load fails with HTTP 409 and the `sudo sysctl iogpu.wired_limit_mb=19456` line while the GPU memory limit is too low (`lai setup --server` prepares a boot LaunchDaemon for it). Pictures: `qwen-image` through ComfyUI in `~/ComfyUI` (own `.venv`, listening on 127.0.0.1:15242).
- Windows or Linux with NVIDIA: the engine in host.toml (`strata` is the Windows default; `lai setup --server --engine E` installs one on Windows, per user). Pictures (`klein`, `zimage`) through ComfyUI under `%LOCALAPPDATA%\lai` (`lai setup --server --image`, no admin); on Linux `lai setup --server` reports what to install by hand.
- One GPU slot: a chat engine or ComfyUI holds the card, never both. A chat request while ComfyUI is busy gets 409 `busy with image` and the other way round; an idle holder is stopped for the other. Image jobs run one at a time.

Per-model engine settings live in `models.toml` under `[chat.X.engines.<engine>]` (an entry without `engines` means llama.cpp with its old arguments); `needs_gpu = "cuda"` limits a model to CUDA servers.

## Models

Defined in [models.toml](./models.toml) (override with `~/.config/lai/models.toml`). One name per model; the server resolves it to the build its engine can run: `variants = { strata = "uncensored-gsq" }` makes `uncensored` run the GSQ-RCO files on a Strata server and the IQ3_XXS file on llama.cpp, `uncensored-gsq` stays valid as a name. Example (a Mac server and a Windows server as two hosts):

```
MODEL       KIND   GPU-BOX         MAC             OPENCODE
cyber       chat   downloaded      downloaded      gpu-box/qwen4-cyber, mac/qwen4-cyber
qwen4       chat   ready (loaded)  -               gpu-box/qwen4 (+images)
uncensored  chat   downloaded      downloaded      gpu-box/qwen4-uncensored, mac/qwen4-uncensored
klein       image  downloaded      -               lai img --model klein
qwen-image  image  -               downloaded      lai img --model qwen-image
zimage      image  downloaded      -               lai img --model zimage
```

- `cyber`: Qwen4 35B A3B Cyber, IQ3_XXS GGUF, 64K context; llama.cpp with MTP drafter, or Strata
- `uncensored`: Qwen4 35B A3B Uncensored; llama.cpp: IQ3_XXS GGUF, 32K context, MTP drafter; Strata: the GSQ-RCO build `uncensored-gsq`
- `qwen4`: Qwen4 35B A3B UD-IQ4_XS for NVIDIA GPUs (strata, llamacpp, betelgeuse; `needs_gpu = "cuda"`)
- `qwen-image`: Qwen-Image 2.1 Uncensored Omni, Q4_K_M GGUF + 4-step Turbo LoRA (macOS servers)
- `klein`, `zimage`: FLUX 2 Klein 4B (default) and Z-Image Turbo (CUDA servers)

No model weights are in this repo; `lai pull` downloads them from their Hugging Face pages (sha256 checked, resumable, `HF_TOKEN` is used when set), and each model's own license applies.

## OpenCode

`lai setup` (on any client) writes one provider per host in hosts.toml, named after the host (`gpu-box/qwen4-cyber`), with the host's address + `/v1`, `options.timeout` 600000 ms so a first request survives a model load, and the models that host can run (so the host must be online; an offline one is skipped). Models and providers you added stay; the `local` and `pc` providers older versions wrote are replaced by the host-named ones.

## More

Design notes and decisions: [PLAN.md](./PLAN.md), [PLAN-hosts.md](./PLAN-hosts.md) (this layout), [PLAN-engines.md](./PLAN-engines.md), [PLAN-image-pc.md](./PLAN-image-pc.md) (measurements for the picture models).

## License

MIT, see [LICENSE](./LICENSE). `patches/` modifies [ComfyUI-GGUF](https://github.com/city96/ComfyUI-GGUF) (Apache-2.0).
