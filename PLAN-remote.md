# Plan: thin `lai server` on the PC, the Mac as client (over the tailnet)

Status: implemented on branch `feat/remote` (everything except the on-machine acceptance checks 2-7, which need the PC and the tailnet).
Deviations: `lai stop` on the PC stops the engine (port 15241, or Strata via its state file) and leaves the server running;
a model unloads explicitly even with requests in flight (only swaps are blocked); the `pc` OpenCode models are the registry
chats with settings for a non-llamacpp engine (now `qwen4`, id = key); `lai setup --server` prints the admin command on
Windows only and also starts the task; engine output goes to `~/.cache/lai/server.log`; a 30 s tick probes `/health`
so a dead Strata server shows as `idle` with an error; Mac keep-awake is `caffeinate -i -w`.
Status of the original text: draft for review. Builds on PLAN-engines.md (branch `feat/engines`).

## Goal

Dénes's PC (`sdnspc`, RTX 4060) runs a small `lai server` from boot. It loads no model until a client asks,
unloads on request or after idle time, and serves chat to the tailnet. The Mac drives it with `lai` and uses
it from OpenCode; it still runs its own models when the PC is off. You decide when the PC is free to use.

## Decisions

- **One port everywhere: 15240** (unregistered, below Windows' dynamic range 49152+; "lai" = 5-2-4 on a phone
  keypad). The Mac's local server moves from 8080 to 15240 too, and the `local` OpenCode entries follow.
- **Direct over the tailnet**, no SSH tunnel, **no API key**: the tailnet ACL already lets only `speier@github`
  reach the PC, on tcp:22 and tcp:15240 (other tailnet users and the PC itself reach nothing), and the server
  listens on the tailnet address only. The Mac's local server listens on 127.0.0.1 only.
- **Thin server, engine on demand.** `lai server` holds no GPU memory while idle.

## `lai server` (PC; the Mac can run the same)

One process, port 15240, listening on the tailnet address only (`tailscale ip -4`; refuses to start without it).

- Control API:
  - `POST /lai/load {"model": "qwen4", "engine": "strata"}`: starts the engine on 127.0.0.1:15241, waits until
    healthy, returns. Engine defaults from `host.toml`. A second load with another model/engine swaps.
  - `POST /lai/unload`: stops the engine (same stop path as `lai stop`), GPU freed.
  - `GET /lai/status`: loaded model and engine, since when, last request, free VRAM/RAM.
- `/v1/*` is a reverse proxy to the engine (streaming passes through). A request without a known model while nothing is loaded: 503
  `{"error": "no model loaded: lai load <model>"}`. The engines only ever listen on 127.0.0.1.
- Auto-load: a `/v1` request naming a registry model that is not loaded loads it first (the request waits;
  Strata ≈ 2 min, llama.cpp ≈ 1 min) with the host's default engine, then is served. A request naming another
  model than the loaded one swaps only when no request is in flight, else 409 `{"error": "busy with <model>"}`.
  Unknown model name: 404. `lai load` stays for warming up ahead.
- Idle unload: no `/v1` request for `idle_minutes` (host.toml, default 20) → unload.
- Sleep: while a model is loaded, the server holds `SetThreadExecutionState(ES_SYSTEM_REQUIRED)` so Windows
  does not sleep mid-session (it counts only keyboard/mouse as activity); after unload the PC sleeps as today.
- Start at boot, nobody logged in: a scheduled task (`Register-ScheduledTask -LogonType S4U`, user `denes`,
  trigger at startup, action `lai server`, restart on failure). Plus a firewall rule: TCP 15240 inbound from
  100.64.0.0/10 only. Both need admin once: `lai setup --server` prints one elevated command; you approve it.

## Client (Mac)

- `host.toml` on the Mac: `server = "http://sdnspc:15240"`. With it set, `lai load|unload|status|bench` talk to
  that server: `lai load qwen4 [--engine strata]`, `lai unload`, `lai status`, `lai bench qwen4`. `--local` runs
  a command on the Mac instead; without `server` everything is local, as today.
- Local `lai chat <model>` keeps working on the Mac, now on 127.0.0.1:15240.
- `lai setup` writes OpenCode providers: `local` → `http://127.0.0.1:15240/v1` (port change only) and
  `pc` → `http://sdnspc:15240/v1`, both with `options.timeout` = 600000 ms so a first request survives auto-load.

## Tailnet ACL

In the grant from `speier@github` to `tag:denes-pc`: `"ip": ["tcp:22", "tcp:15240"]`; test
`{"src": "speier@github", "accept": ["tag:denes-pc:15240"]}`. The PC still reaches nothing.

## Must keep working

PLAN.md and PLAN-engines.md commands on both machines, except the deliberate port change 8080 → 15240
(OpenCode `local/*` entries are rewritten by `lai setup`; anything else pointed at :8080 must change: listed
in the commit message). `lai chat` on the PC stays local-only.

## Edge cases

- Load while another load is starting: second request waits or gets 409, never two engines.
- Engine crashes: status shows it, `/v1` → 503, next load starts clean.
- Client streams for longer than `idle_minutes`: an open request counts as activity until it ends.
- PC rebooted mid-session: the server comes back empty; the client's next request gets the 503 hint.
- `lai stop` on the PC itself: unloads too (same path).

## Acceptance

1. `go vet`, `go test` (proxy, idle timer with a fake clock, load/unload state machine), Windows build.
2. Mac: `lai status` without a model: idle, GPU ~0 MB used. Another tailnet user's device: connection refused by the ACL.
3. `lai load qwen4` → `lai bench qwen4` ≈ 60+ tok/s (Strata); `lai unload` → GPU < 200 MiB.
4. Idle 20 min after the last request → unloaded; the PC then sleeps on its own schedule.
5. PC reboot, nobody logs in: `lai status` answers within 5 min, no model loaded.
6. From the LAN (192.168.50.x) port 15240 is closed; from the tailnet it is open.
7. OpenCode on the Mac: `pc/qwen4` answers with nothing loaded (auto-load), then at full speed; `local/qwen4-cyber` works at :15240 with the PC off.

## Open questions

1. Cyber/Uncensored on the PC: do the GGUFs run on Strata? Test before listing them for the PC.
