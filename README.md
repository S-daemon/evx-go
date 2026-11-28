# evx — a standalone Muse client, in Go

`evx` is a standalone desktop client for Muse, written in Go. It talks to
your personal Muse VM the same way the muse.ai web app does: browser cookies
→ access token → hatch token → a Noise_XX tunnel over WebSocket, with
protobuf envelopes carrying JSON requests.

This is the Go rewrite of the Python `evx` CLI. Same protocol, same login
flow — but a single static binary, compiled by GitHub Actions, and (soon) a
real GUI instead of a terminal UI.

## Status

**v0.2.6 — One turn at a time, real chat titles.** The reconnect now
retries the dial 3 times (a 502 while the gateway is briefly unreachable
no longer ends the session); a second message sent while Muse is replying
waits in a visible queue and goes out when the turn closes, instead of
opening a second stream; side chats are recognised with the reference's
`is_primary` rule first, so older chats no longer open as the main chat;
and a fresh side chat takes its title from the first message sent in it
instead of staying "untitled". The core works and is tested
offline against a fake Noise gateway (handshake, envelopes, chunk
reassembly, chat.history, send + reply polling, media.raw download). The Wails desktop app is
built on top of it: sidebar with all chats, message list with images,
file cards and presentation cards rendered from the event data (the
`[image:...]` / `[[hatch_widget:...]]` placeholders are stripped, like the
web app does — including bare `workspace/...` attachment paths and
placeholder-only events, fixed in v0.2.5 after a web-sent image showed up
as raw placeholder text), option-widget buttons, file attach (sent as text for now),
new chat. The window starts at 1150×650, is resizable, and the layout
adjusts (sidebar shrinks, then collapses to icons). Other tabs (Feed, Goals,
Ideas, Tasks, Mail, Files) are honest stubs for now. What is **not** in
yet: sending a file as a real file — the gateway has no upload route, so
the web app's upload endpoint still has to be found — plus the
multi-browser cookie readers (Firefox/Chromium/CDP), `keepalive`,
and `export-cookies`. Those land on top of this engine.

## Install

Download the binary for your OS from
[Releases](https://github.com/S-daemon/evx-go/releases) (built by GitHub
Actions on every tag). Or build it yourself:

```sh
go build -o evx ./cmd/evx
```

Go 1.23+ is enough. No CGO, no other toolchain.

## Desktop app

The Windows app is built by GitHub Actions (the `desktop` job) — download
`evx.exe` from
[Releases](https://github.com/S-daemon/evx-go/releases) or the workflow
artifacts. Run it: it logs in from a `cookies.txt` (same file as the CLI)
and shows your chats. To build it locally you need the Wails CLI and the
platform webview toolchain (WebView2 on Windows; GTK + WebKitGTK on
Linux):

```sh
go install github.com/wailsapp/wails/v2/cmd/wails@v2.17.1
wails build -platform windows/amd64   # on Windows
wails build                           # on Linux/macOS
```

## Usage

```sh
evx login --cookie-file cookies.txt   # cookies -> tokens -> VM
evx status                            # are the cookies still alive?
evx send "hola"                       # send to the main chat, print replies
evx send "hola" --session-id <id>     # send to a side chat
evx sessions                          # list your chats (raw JSON)
evx doctor                            # diagnose the login pipeline
```

`evx login` reads a `cookies.txt` exported from the browser (muse.ai open
in the tab). Tokens and cookies are never printed.

Output is JSON on stdout, like the Python client. Exit codes: 0 ok,
2 usage/auth, 3 gateway error, 4 no reply in time.

## How it works

- `internal/login` — the three HTTPS calls (auth/check, session,
  hatch/token) through a Chrome-impersonating TLS client
  (`bogdanfinn/tls-client`), because muse.ai wants browser headers and a
  browser TLS fingerprint.
- `internal/gateway` — Noise_XX_25519_AESGCM_SHA256 over the hatch
  WebSocket (`flynn/noise` + `coder/websocket`), protobuf envelopes built
  dynamically from the vendored descriptors (`desc0.bin`, `desc1.bin`) and
  the 402-method route table (`routes.json`).
- `internal/cookies` — `cookies.txt` parsing (Netscape jar, JSON, bare
  header line) and the exported-files lookup.
- `internal/config` — `~/.config/evx/` and the stable per-machine node id.
- `internal/app` — the logic behind the desktop app: login state, chat
  list, history, send, new chat. The Wails `app.go` at the repo root is a
  thin wrapper around it.
- `frontend/` — the desktop UI (HTML/CSS/JS, built with Vite).

The envelope types come from generated descriptors vendored from the
reference client `muse-cli` (MIT, Nik Ships), which extracted them from the
muse.ai web bundle. They are generated data: do not hand-edit them. If the
protocol drifts, re-derive them from a fresh web bundle.

## Layout

```
cmd/evx/            the CLI
internal/config/    config dir + node id
internal/cookies/   cookies.txt parsing
internal/login/     cookies -> tokens -> VM
internal/gateway/   Noise tunnel + protobuf envelopes + chat
.github/workflows/  CI: build the binaries for Windows/macOS/Linux
```

## License

MIT — Copyright 2026 J_F / Evxkyr.
