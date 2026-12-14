# Plan: one way to see and use the models (UX/DX)

Status: implemented on branch `feat/ux` (approved 2026-12-14, no transition period: the user is the only user).

Implementation notes (changes to the plan):
- `qwen4` has a `llamacpp` engine entry (for the PC's `--engine llamacpp`), so "mac if it has llamacpp settings" would list it on the Mac; `[chat.qwen4]` got `pc_only = true` to keep the table above true.
- `lai chat` streams the answer; reasoning is skipped, except when the reply has no answer at all (then the reasoning prints, with a note on stderr). Notices go to stderr, only the answer to stdout.
- `lai chat` on the Mac with no server starts `lai serve <model>` as a child (log `~/.cache/lai/serve.log`), says so, and leaves it running (`lai stop`).
- `lai chat` flags: `--pc`, `--local`; `--ctx`, `--port`, `--engine`, `--` error with "use lai serve".
- `GET /lai/models` returns `{"models":[{key,kind,downloaded,loaded,engine}]}`; `uncensored` is not in it (the client maps it to `uncensored-gsq` via `pc`). The PC-hidden build `uncensored-gsq` is not a table row; `lai pull uncensored-gsq` stays valid.
- `lai status` prints "this machine", then the PC block; the PC block's first line is now `pc:` (was `server:`).

## Problem today

- `lai chat cyber` does not chat: it starts a local API server on :15240. `lai load cyber` does the same on the
  PC. Two verbs for one idea, and "chat" is the wrong word for it.
- `lai list` shows only this machine's files; nothing says where a model runs, whether the PC has it or has it
  loaded, or how to use it from OpenCode.
- `uncensored` (Mac, llama.cpp) and `uncensored-gsq` (PC, Strata) are one model to a person, two keys to lai.

## Mental model

Two places: **mac** (this machine) and **pc** (`server` in host.toml). A model has one name; lai knows where it
runs. Every command that uses a model goes to the PC when the model runs there, else local; `--local` / `--pc`
force it.

## Commands

| Command | Does |
|---|---|
| `lai models` (`list` stays as alias) | the table below |
| `lai chat <model> ["question"]` | **new meaning**: talk to the model in the terminal (one question, or a REPL without one). Loads it where it runs. |
| `lai serve <model>` | today's `lai chat`: start the API server on this machine (:15240), for OpenCode `local/…` |
| `lai load <model>` / `lai unload` | warm up / free the PC (OpenCode `pc/…` also loads on its first request) |
| `lai img "prompt" [--model klein]` | image; PC models go to the PC |
| `lai status` | both places: what is loaded, idle timer, free VRAM/memory |
| `lai pull <model>` | download on this machine (on the PC: run it there) |
| `lai stop` | stop what lai started on this machine |
| `lai help` | grouped: use / manage / machines, with 3 examples |

No transition: `lai chat` with server flags (`--ctx`, `--port`, `-- engine args`) is an error that says
"use lai serve". README, usage and `lai setup` hints use the new names.

`lai setup` and `lai models` list only the models that run on this machine as "to pull": the PC no longer
suggests `lai pull qwen-image` or `lai pull uncensored`, the Mac no longer suggests `lai pull qwen4`. A model
whose drafter lives in another model's dir (cyber's MTP drafter in ~/models/qwen4-uncensored) counts as
downloaded on the PC when its own engine there (strata) needs no drafter.

## `lai models`

```
MODEL        KIND   RUNS ON  HERE          PC                OPENCODE
qwen4        chat   pc       -             ready (loaded)    pc/qwen4 (+images)
cyber        chat   mac, pc  downloaded    downloaded        local/qwen4-cyber, pc/qwen4-cyber
uncensored   chat   mac, pc  downloaded    downloaded        local/qwen4-uncensored, pc/qwen4-uncensored
qwen-image   image  mac      downloaded    -                 lai img --local
klein        image  pc       -             downloaded        lai img (default on pc)
zimage       image  pc       -             downloaded        lai img --model zimage
```

PC columns come from a new `GET /lai/models` on the server (key → downloaded / loaded); PC offline: "pc: offline".

## One name per model

`[chat.uncensored]` gets `pc = "uncensored-gsq"`: on the PC the name `uncensored` (and OpenCode
`pc/qwen4-uncensored`) runs the GSQ-RCO files. `uncensored-gsq` stays valid as a key. Same field lets any Mac
model name its PC build later.

## Must keep working

OpenCode ids already written to opencode.json (`pc/qwen4-uncensored-gsq` keeps working as an alias), `lai serve`
= old `lai chat` byte-for-byte (golden argv tests), load/unload/status/bench routing, `--local`.

## Acceptance

1. `lai models` on the Mac with the PC on and off.
2. `lai chat cyber "hi"` answers from the PC; `lai chat cyber --local "hi"` from the Mac; `lai chat cyber` alone opens a REPL.
3. `lai serve cyber` = old `lai chat cyber` (golden test); `lai chat cyber --ctx 8192` errors with "use lai serve".
5. `lai setup --dry-run` on the PC shows no todo for Mac-only models, on the Mac none for PC-only ones.
4. `pc/qwen4-uncensored` in OpenCode runs the GSQ build on the PC.

