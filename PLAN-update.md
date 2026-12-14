# Plan: lai updates itself, on the client and on servers (no ssh)

Status: implemented on `feat/update`.

Deviations: the workflow builds with `-trimpath -s -w` and publishes with `gh release create`; actions are pinned to
commit SHAs. systemd `Restart=always` (was on-failure); plist and unit set `LAI_SUPERVISED=1`. A server started by an
update has `LAI_RESTARTED=1` and retries binding its listen port for 30 s. `--check -H host` compares the host's
reported version with the latest release. `lai version` shows `(latest: vX)` also for dev builds. The endpoint also
answers 409 while a pull runs, and 400 for a dev build without `force`. An existing LaunchAgent or systemd unit
(written before this) lacks `LAI_SUPERVISED=1`: run `lai setup --server --autostart` once before the first
`lai update -H` of that server, else launchd/systemd would also restart the process the old server detached.

## Releases (GitHub Actions, the repo is public)

- `.github/workflows/release.yml` on a pushed tag `v*`: `go vet`, `go test`, then build with
  `-ldflags "-X main.version=<tag>"` for darwin/arm64, darwin/amd64, linux/amd64, linux/arm64, windows/amd64;
  upload `lai_<os>_<arch>` (`.exe` on Windows) and `checksums.txt` (sha256) to the GitHub release of the tag.
- Versions are semver tags; the first is `v0.1.0`. Builds without `-X` stay "commit (date)" (dev builds).

## Client: `lai update`

- `lai update [--check] [--to vX.Y.Z] [--force]`: reads the latest release (or `--to`) from
  `api.github.com/repos/dendora/local-ai/releases`, downloads this OS/arch's asset, checks its sha256 against
  `checksums.txt`, replaces the running binary:
  - macOS/Linux: write next to it, `rename` over it (atomic).
  - Windows: rename the running `lai.exe` to `lai.exe.old` (allowed while it runs), move the new one in;
    any `lai.exe.old` is deleted at the next start.
- Same version: "up to date". A dev build is replaced only with `--force` (it cannot be compared).
  `--to` an older tag is allowed (downgrade). `--check` only prints current → latest.
- `lai update --all`: this client, then every host in hosts.toml (below), one line per host.

## Server: `lai update -H <host>`

- `POST /lai/update {"to":"vX.Y.Z"?, "force":bool}` (same trust model as the rest of the API: no key, the
  network is the gate). The server does the client steps on its own binary, answers `{"from","to"}`, then
  restarts itself: unload the model, stop ComfyUI, close the listener, and
  - under a supervisor that restarts on exit (LaunchAgent KeepAlive, systemd `Restart=always`; the unit/plist
    set `LAI_SUPERVISED=1`): exit with code 75;
  - otherwise (Windows scheduled task, by hand): start the new binary with the same arguments as a detached
    process outside the task's job (Windows: `CREATE_BREAKAWAY_FROM_JOB | DETACHED_PROCESS`), then exit 0.
- The client waits until the host answers `/lai/status` with the new version (timeout 60 s) and prints
  `pc: v0.1.0 → v0.2.0`.
- It only ever installs an asset from this repo's releases that matches `checksums.txt`: the worst a caller on
  the network can do is move the server to another official release.
- A job in flight (chat request or picture) → 409 `busy`, retry later.

## Status and version

`lai version` adds `(latest: vX)` when a newer release exists (one GitHub call, 2 s timeout, silent offline).
`/lai/status` already carries the server's version.

## Our rollout (not in the code)

1. Tag `v0.1.0` → release built by Actions.
2. Mac: `lai update --force` (from the dev build). PC: one last copy over ssh of the v0.1.0 `lai.exe`
   (its current server has no `/lai/update`).
3. From then on: `lai update --all`.

## Must keep working

Everything else; `lai server` started by the scheduled task, LaunchAgent and systemd unit as today;
`make install` dev builds.

## Acceptance

1. Tag → release with 5 binaries + checksums.txt; `lai version` on one prints `v0.1.0`.
2. `lai update --check` / `lai update` on the Mac; `lai update -H pc` moves the PC server to the new tag without
   ssh, the scheduled task's server keeps serving (and starts at the next boot as before).
3. Tests: asset choice per OS/arch, checksum mismatch refuses and leaves the binary, Windows rename dance (with
   a temp dir), dev build needs --force, server update endpoint with a fake release server and a fake restart,
   409 while busy, client wait for the new version.
