# Tandem

[![CI](https://github.com/mherzog4/tandem/actions/workflows/ci.yml/badge.svg)](https://github.com/mherzog4/tandem/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/mherzog4/tandem?sort=semver)](https://github.com/mherzog4/tandem/releases)
[![Go](https://img.shields.io/github/go-mod/go-version/mherzog4/tandem)](go.mod)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

**A shared workspace for coding-agent sessions.** Run a persistent host on
your machine: places, inherited instructions and `DOMAIN.md`, invites, and
roles. Wrap Claude Code, Codex, pi, Gemini, Aider, Factory, or any command
as isolated sessions. A stakeholder still joins from a browser with no
install, writes into the prompt, and cannot execute unless you grant it.

Classic one-shot pairing (`tandem claude`) is unchanged. The Roam-style
host is `tandem serve`.

## Why

Today the work passes from stakeholder to engineer to agent, and every hop
loses detail. The stakeholder describes what they want, the engineer rewrites
it as a prompt, the agent builds, and the misunderstanding surfaces days
later. Tandem drops the lossy middle hop for the part that matters most:
natural language. The stakeholder writes the intent in their own words,
straight into the prompt, while the engineer edits it, gates execution, and
adds the technical framing. A live Domain Board in the EventStorming style
records the shared vocabulary into `DOMAIN.md`, which the agent reads as
context on the next turn.

Full product rationale: [prd.md](prd.md).

## How it works

The host CLI (`tandem`) wraps the agent in a PTY and keeps the only handle to
its stdin. A relay forwards end-to-end-encrypted frames between the host and
its guests; it only ever sees ciphertext, because the session key rides in the
join link's `#` fragment, which browsers never send to a server. The guest
joins in a browser with no install. What they type shows up live in the
engineer's prompt; the engineer reviews or edits it and presses Enter as usual.
Guests cannot execute. Their terminal is read-only and their keystrokes have
no path to the PTY, and every injected keystroke passes an Ed25519 signing
check first. That is a structural guarantee, not a hidden button. See
[docs/protocol.md](docs/protocol.md).

```mermaid
flowchart LR
    subgraph HOST["Engineer's machine (tandem CLI)"]
        direction TB
        AGENT["coding agent<br/>(claude, codex, aider…)"]
        PTY["ptywrap<br/>holds the only stdin"]
        BROKER["broker<br/>authoritative Composer + Board"]
        INJ["signed injector<br/>(Ed25519-verified)"]
        AGENT <--> PTY
        PTY -->|"output, secrets masked"| BROKER
        BROKER -->|"host-signed keystrokes"| INJ
        INJ --> PTY
    end
    HOST <==>|"AES-256-GCM over wss"| RELAY["relay<br/>stateless, ciphertext only,<br/>never holds the key"]
    RELAY <==>|"AES-256-GCM over wss"| BROWSER
    subgraph BROWSER["Stakeholder's browser (no install)"]
        direction TB
        VIEW["terminal view<br/>(read-only)"]
        COMPOSE["Prompt Composer<br/>+ Domain Board"]
    end
```

The gated loop: a stakeholder's keystrokes reach the agent only after the
engineer runs them, and only through the signing chokepoint.

```mermaid
sequenceDiagram
    participant G as Stakeholder (browser)
    participant R as Relay
    participant H as Engineer (tandem)
    participant A as Coding agent (PTY)

    A->>G: terminal output (redacted, encrypted via R)
    G->>H: keystrokes as Composer ops (encrypted via R)
    H->>A: inject as signed keystrokes
    A->>G: the prompt now shows the text
    Note over G,A: the stakeholder can type, never run
    H->>A: engineer presses Enter (their keyboard only)
    A->>A: runs the prompt
```

## Install (host)

```sh
curl -fsSL https://raw.githubusercontent.com/mherzog4/tandem/main/scripts/install.sh | sh
```

Installs to `~/.local/bin`, no sudo. If that directory is not on your `PATH`,
the installer prints the one line to add it. Override the location with
`TANDEM_BIN_DIR` (for example `TANDEM_BIN_DIR=/usr/local/bin`, which does need
sudo).

On a Mac you can also use Homebrew:

```sh
brew tap mherzog4/tandem https://github.com/mherzog4/tandem
brew install tandem
```

macOS (arm64/x86_64) and Linux (x86_64/arm64). Windows runs under WSL. Guests
need nothing but a browser.

After installing, `tandem doctor` checks the relay and your terminal before
your first session.

## Host server (places, sessions, roles)

```sh
tandem serve                 # http://127.0.0.1:8787
tandem serve status
tandem serve stop
tandem plugin install ./my-plugin
tandem plugin install https://github.com/example/tandem-plugin.git
tandem machine set --place <id> --host build.example --user deploy --identity /home/me/.ssh/id_ed25519
tandem terminal start --place <id>
```

The first start creates `~/.tandem/data` (mode 0700) and prints an owner
link. Open it, create a workspace, start a session, and invite people.
Roles (Admin, Editor, Participant, Viewer, None) are enforced on the host.
The default session policy is **stakeholder**: a Participant writes the
prompt; only Admin runs it. Anonymous guest links still work and land as
Participant. The host session page includes calls, reader mode,
pass-control, and the prompt-guard banner. Viewers can read and join a
call; they cannot take control or override a halt. The shell and
session page show a live presence roster for places you can read.
Admins install plugins from a folder or git URL. Each place has a
Domain Board that writes `DOMAIN.md` in the workspace; Viewers read
and Editors confirm cards. Admins can attach an SSH machine to a
place and start persistent local or SSH terminals; Viewers can watch
a terminal and cannot type into it. An Admin can switch a session to
chat mode: people talk on a persisted chat log, and the wrapped agent
runs only when an Admin submits.

Sessions can also publish the classic encrypted guest link through the
relay, so a stakeholder joins exactly as before. The relay still sees
ciphertext only; the host decrypts and then applies roles.

See [docs/architecture.md](docs/architecture.md), [docs/plugins.md](docs/plugins.md),
and [docs/roadmap.md](docs/roadmap.md).

## Classic one-shot session

```sh
tandem claude          # or codex, aider, gemini, or any command
```

`tandem` connects to the hosted relay by default, copies a join link to your
clipboard, and pauses so you can share it before the agent takes the screen.
Send the link to your stakeholder, then press Enter to launch.

The loop: they type in the browser, it appears live in your agent's prompt,
you review or edit it, and you press Enter like normal. They can watch and
write the prompt, but only your keyboard runs anything.

| Key or flag | What it does |
|-------------|--------------|
| Enter | run the visible terminal line as usual |
| `Ctrl-]` | pass control to the next guest, then back to you (the guest gets a **▶ run** button) |
| `Ctrl-\` | privacy shutter (guest sees a paused card) |
| `--no-mirror` | stop mirroring into the prompt; guests compose in a side panel and `Ctrl-]` sends it |
| `--no-wait` | launch immediately instead of pausing to share the link |
| `--relay wss://…` / `TANDEM_RELAY` | use a different relay |
| `--no-share` | run locally with no session |

Guest emoji reactions flash in your terminal title for three seconds.

### Pass control

Like Tuple's "pass control", `Ctrl-]` hands full control of the agent
terminal to a guest. The title shows `🎮 <name> has control`. That guest's
terminal view gets a purple outline and takes their keyboard and mouse:
every key, click, and scroll goes to the agent, including slash menus,
permission prompts, Ctrl-C, and the shell. They also get a **▶ run** button
(Ctrl+Enter) for the shared prompt. Everything goes through the same signed
injector as your own keys. Press `Ctrl-]` until the title drops the 🎮 to
take control back. A guest who leaves loses it. Your own keyboard always
keeps working. See [docs/protocol.md](docs/protocol.md#host-granted-control).

Warning: Give control only to people you would give your keyboard to.
Control reaches anything the agent's terminal can reach. The prompt guard
below stops the dangerous cases that it recognizes, not all of them. To
confirm every guest submit yourself, start with `--strict-control`.

### Desktop control

Start with `--desktop-control` to give the guest who has control your real
mouse and keyboard, as in Tuple. Open your host link (the one with `&h=`)
in a browser, join the call, and share your entire screen. When you pass
control with `Ctrl-]`, the guest's view of your screen gets a purple
outline: their clicks, drags, scrolls, and keys go to your machine. Click
the tile's caption to view it full screen. Each Enter (or Ctrl-J, Ctrl-M,
Ctrl-O, Ctrl-X) they type passes the prompt guard. With `--strict-control`,
clicks and Ctrl/Alt/Cmd shortcuts are halted too, so the guest can only
type, move, and scroll. Taking control back or a guest leaving releases any held
mouse button.

- macOS: give your terminal app Accessibility permission (System Settings >
  Privacy & Security > Accessibility). Tandem drives input with the
  built-in `osascript`; it installs nothing.
- Linux (X11): install `xdotool`.
- Anything else (for example Wayland): set `TANDEM_DESKTOP_HELPER` to a
  program that reads one JSON event per line on stdin (see
  `internal/desktop`).

Warning: Desktop control reaches your whole machine, not only the agent.
The guard sees the text a guest types, not what a click lands on. Use it
only with people you trust, and keep your hand near `Ctrl-]`. It uses the
main display and a US key layout.

### Prompt guard

Every submit from a guest passes a classifier first: the **▶ run** prompt,
each Enter (and Ctrl-J, Ctrl-O, Ctrl-X, Ctrl-Z, Shift-Tab) under remote
control, each Enter on
a controlled desktop, and, while an agent permission prompt is on screen,
the keys that answer it (`1`-`3`, `y`, `a`). If it looks dangerous
(for example `rm -rf`, a force push, `DROP TABLE`, `curl … | sh`, reading
`.env`, "wipe the production database", "disable auth"), Tandem halts it:
the key is dropped, the text stays in the input line, your bell rings, and
the title says `⛔ halted <name>: <reason>`. Read the line and press Enter
yourself if you agree. Your own Enter is never blocked. When the guests'
prompt starts to match a rule, the title also warns you with
`⚠ risky prompt` before you press Enter.

The local rules always run with no network. With `ANTHROPIC_API_KEY` set,
an LLM classifier (`claude-haiku-5-5`, or `TANDEM_GUARD_MODEL`) also checks
text that passes the rules. It has a 4-second limit. If the API fails, the
submit is halted for you to decide (fail closed). While your privacy
shutter is on, every guest submit is halted, because the guard can't see
the screen. With `--strict-control`,
every guest submit is halted, and you press Enter for each one. The guard sees only the redacted stream that
guests see.

### Call: voice, webcam, and screen share

Click **📞 call** in the browser view to join the call, **📷** for your
webcam, and **🖥 share screen** to share a screen or window at up to 5K.
Click any video tile to view it full screen. Screen shares keep their
resolution and drop frame rate under congestion, so code stays sharp. To
take part as the host, open your host link (the one with `&h=`) in a
browser; it uses one of the three seats. Audio and video go browser to
browser over WebRTC, encrypted with DTLS-SRTP, and never pass through the
relay. The relay carries only the sealed signaling. Participants in a call
can see each other's network addresses, as in any peer-to-peer call. By default, connection setup uses a public STUN
server only, so very strict networks may fail to connect. Set
`TANDEM_ICE_SERVERS` on your relay to add a TURN server (see below).

### Stable room links

A normal session gets a new link every time. A room keeps one link, so you
can put it in a Slack channel or a calendar invite:

```sh
tandem room standup            # print the link (creates the room once)
tandem --room standup claude   # host the room
tandem room standup rotate     # new secrets: every old link stops working
```

Guests who open the link early see a waiting message and join as soon as
you start. The room's secrets live in `~/.tandem/rooms/standup.json`
(mode 0600). The relay derives the room ID from a claim secret, so only
your machine can host the room, and the key still rides the `#` fragment.
Anyone who ever had the link can join every later session in that room,
so use `--approve` or `--allow` with rooms, and rotate when someone should
lose access.

## Triggers

Triggers run your own scripts on session events. Use them to automate the
edges of a pairing session, for example to add a `Co-Authored-By` trailer when
a stakeholder joins.

Put an executable file at `~/.tandem/triggers/<pack>/<event>`. Set
`TANDEM_TRIGGERS_DIR` to use a different root. Every pack that has a script for
the event runs.

| Event | When it runs | Extra env |
|-------|--------------|-----------|
| `session-started` | the agent launches | `TANDEM_AGENT` |
| `guest-joined` | a guest joins | `TANDEM_AGENT`, `TANDEM_GUEST_NAME` |
| `guest-left` | a guest leaves | `TANDEM_AGENT`, `TANDEM_GUEST_NAME` |
| `session-ended` | the agent exits (tandem waits for it) | `TANDEM_AGENT` |

Each script also gets `TANDEM_EVENT`. Scripts run in the session's working
directory, their output is discarded, and each event has a 10-second limit.
The join link is never passed, because its `#` fragment is the session key.
`TANDEM_GUEST_NAME` is guest-supplied text: treat it as data and never `eval`
it.

```sh
mkdir -p ~/.tandem/triggers/coauthor
cat > ~/.tandem/triggers/coauthor/guest-joined <<'SH'
#!/bin/sh
printf '\nCo-Authored-By: %s\n' "$TANDEM_GUEST_NAME" >> .git/tandem-msg
git config commit.template .git/tandem-msg
SH
chmod +x ~/.tandem/triggers/coauthor/guest-joined
```

The link's `#` fragment holds the encryption key and never reaches the relay,
which forwards ciphertext only.

## Deploy your own relay (Railway)

Guests join through the relay, so it has to be publicly reachable over `wss://`.
The relay is a stateless single binary. Deploy it to Railway, which builds the
Dockerfile remotely so you need no local Docker:

```sh
railway init                                              # create the project
railway up                                                # remote build + deploy
railway domain                                            # get https://<name>.up.railway.app + TLS

# point join links at the public URL, then redeploy so it takes effect:
railway variables --set TANDEM_BASE_URL=https://<name>.up.railway.app
railway up
```

Then hosts connect to it:

```sh
tandem --relay wss://<name>.up.railway.app claude
```

Sessions live in the relay's memory, so keep it at one replica for now
(scale-out needs session affinity). Railway provides TLS automatically and
health-checks `/healthz`. The relay never sees plaintext or the encryption key
wherever it runs.

Public-endpoint limits, all optional env vars with sane defaults:

| Var | Default | Meaning |
|-----|---------|---------|
| `TANDEM_MAX_SESSIONS` | 200 | concurrent sessions cap |
| `TANDEM_CONN_PER_MIN` | 30 | new connections/minute per IP |
| `TANDEM_CONN_BURST` | 10 | per-IP burst allowance |
| `TANDEM_ICE_SERVERS` | public STUN | JSON array of WebRTC ICE servers for calls, for example `[{"urls":"turn:turn.example.com:3478","username":"u","credential":"p"}]`. Every guest can read these credentials, so use a TURN account limited to this relay. |

The relay pings each connection every 30s and reaps dead peers, so a host whose
network drops does not hold a session (a live but quiet session is kept). It
reads `X-Forwarded-For` for the real client IP behind the proxy.

## Develop

```sh
go test ./...        # tests
go build ./...       # build all
```

To cut a release, either push a `v*` tag (CI builds and publishes the
binaries) or cut one locally with no CI:

```sh
scripts/release.sh v0.1.0
```

That cross-compiles all four targets on your machine and publishes the GitHub
Release directly, using zero Actions minutes.

## Documentation

| Doc | Covers |
|-----|--------|
| [docs/architecture.md](docs/architecture.md) | Roam-style host: places, roles, workers, plugins |
| [docs/plugins.md](docs/plugins.md) | plugin manifest and API v1 |
| [docs/roadmap.md](docs/roadmap.md) | remaining milestones after this foundation |
| [docs/pivot.md](docs/pivot.md) | why the host is Go and still wraps CLI agents |
| [docs/protocol.md](docs/protocol.md) | wire protocol and the gated-input guarantee |
| [docs/compat.md](docs/compat.md) | agent compatibility, `--no-mirror`, dictation |
| [docs/latency.md](docs/latency.md) | latency targets and how they are measured |
| [prd.md](prd.md) | original pairing requirements (classic path) |

## Contributing

Contributions welcome. See [CONTRIBUTING.md](CONTRIBUTING.md), keep the
[security invariant](docs/protocol.md) intact, and run `go test -race ./...`.
Be kind ([Code of Conduct](CODE_OF_CONDUCT.md)). Found a vulnerability? Follow
[SECURITY.md](SECURITY.md) and report it privately rather than opening an issue.

## License

[MIT](LICENSE) © Matt Herzog
