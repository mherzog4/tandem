# Tandem architecture (Roam-style host)

Tandem is a self-hosted multiplayer workspace for coding-agent sessions.
The host runs a persistent server on a machine you control. Places form a
tree, things inherit down that tree, and wrapped CLI agents (Claude Code,
Codex, pi, Gemini, Aider, or any command) run as isolated session workers.

This document describes the host added in the Roam pivot. The original
one-shot `tandem claude` path is unchanged; see [protocol.md](protocol.md).

## Decisions

1. **Stack.** Stay in Go. Do not rewrite to TypeScript or fork Pi Roam.
2. **Agents.** Keep wrapping external CLI agents in a PTY. Do not build a
   native LLM harness.
3. **Auth and reach.** Identities, invites, groups, and roles live on the
   host. The existing encrypted relay remains optional zero-knowledge
   transport. Anonymous guest links still work.

## Components

```
browser  ──HTTP/WS──►  tandem serve  ──PTY──►  claude / codex / pi / sh
   │                      │
   │                      ├── store (~/.tandem/data, 0700)
   │                      ├── plugins (folder / HTTP / builtin)
   │                      └── hostlink ──AES-GCM──► relay ──► guest browser
   │
   └── classic guest link (/s/<id>#k=…) still served by the relay
```

| Piece | Package | Role |
|-------|---------|------|
| Places tree + thing inheritance | `internal/places` | Global → workspace → session; config things flow down |
| Durable store | `internal/store` | Atomic JSON snapshot, private data dir |
| Identity, invites, RBAC | `internal/access` | Tokens, groups, grants, role ticks |
| Session workers | `internal/worker`, `internal/ptywrap.Start` | One detached PTY per live session |
| SSH machines + terminals | `internal/machine`, `internal/term` | Inheritable SSH targets; persistent local/SSH PTYs |
| Plugins | `internal/plugin` | Manifest + process/HTTP/builtin, hot reload |
| Host server | `internal/serve` | HTTP API, local session WS, relay attach |
| Classic session | `cmd/tandem` + `internal/broker` | Unchanged one-shot wrap |

## Places and things

- **Global** is created on first `tandem serve`.
- A **workspace** sits under Global or another workspace.
- A **session** is a place that owns one wrapped CLI worker.
- **Things** have a kind (`instructions`, `document`, `domain`, `agent`,
  `env`, `defaults`, `machine`) and a name. Configuration kinds inherit.
  A child overrides by writing the same kind+name, or disables the
  inherited thing. Documents stay in the place where they live.
- A **machine** thing stores an SSH target (`host`, `port`, `user`,
  optional `identityFile`, `knownHosts`, `cwd`, SSH agent). Host-key
  checking is strict. Only Admin may write or see key paths.
- The Domain Board still serializes to `DOMAIN.md` in a classic session.
  On the host, a `domain` thing is the inherited form of that model, and
  the `tandem.domain` plugin reads and writes `DOMAIN.md` in the place
  workspace. Viewers read; Editors and Admins mutate.

## Roles

Roles: **Admin**, **Editor**, **Participant**, **Viewer**, **None**.
A grant on a place holds for descendants unless a child overrides it or
the child is **Private** (Private drops inheritance from above).

Default session policy is **stakeholder** (Tandem's original invariant):

| Role | Read | Compose | Write things | Submit / PTY |
|------|------|---------|--------------|--------------|
| Viewer | yes | no | no | no |
| Participant | yes | yes | no | no |
| Editor | yes | yes | yes | no (stakeholder) / yes (open) |
| Admin | yes | yes | yes | yes |
| None | no | no | no | no |

Anonymous guest links receive **Participant** on that session, so a
stakeholder can still write the prompt and cannot execute. Host-granted
control (`Ctrl-]` on the classic path, **pass control** on the host
session page) is unchanged.

Host session chrome (`/session/<id>`) uses this matrix. Viewers can
open reader mode, join a call, and watch control/guard status. They
cannot request, take, or pass control, and they cannot approve a
prompt-guard halt.

| Role | Reader / call / status | Request & hold control | Pass / revoke | Guard approve | Submit |
|------|------------------------|------------------------|---------------|---------------|--------|
| Viewer | yes | no | no | no | no |
| Participant | yes | yes | no | no | no (unless holding control) |
| Editor | yes | yes | no | no | no stakeholder / yes open |
| Admin | yes | hold if granted | yes | yes | yes |
| None | no | no | no | no | no |

The relay never sees bearer tokens or roles. After the host decrypts a
guest frame it enforces RBAC, then applies the existing broker allowlist.

Persistent terminals are a separate execute surface from agent
sessions. Viewer and above may read output. Only Admin may start,
stop, type into, or resize a terminal, or configure an SSH machine.
Editor open-policy submit does not grant a shell. Guests never reach
`/api/terminals` or `/ws/terminal/`.

| Role | Read terminal | Start / input / resize / stop | Configure SSH machine |
|------|---------------|-------------------------------|------------------------|
| Viewer | yes | no | no |
| Participant | yes | no | no |
| Editor | yes | no | no |
| Admin | yes | yes | yes |
| None | no | no | no |

## Sessions

`POST /api/sessions` creates a session place, starts a detached PTY, and
optionally connects to the relay so the classic guest client can join.
Many sessions run at once; output is isolated. A browser reconnects to
`/ws/session/<id>` and receives a sequenced scrollback replay: the
client resets the terminal, then applies only newer PTY frames. A host
restart marks previously running sessions exited (the PTY cannot
survive the process).

## Terminals

`POST /api/terminals` starts a detached PTY bound to a place. If the
place resolves a `machine` thing, the host dials SSH with
`golang.org/x/crypto/ssh` (PTY, window-change, keepalives, bounded
handshake). Otherwise it starts a local shell. Browsers attach at
`/ws/terminal/<id>`, receive sequenced scrollback, and may detach
without stopping the PTY. SSH dial never holds the server mutex, so
an unreachable host cannot stall `/api/state`. A host restart marks
previously running terminals exited.

## Presence

The host tracks live sockets per place, session, and terminal:
signed-in watch tabs (`/ws`), local session pages (`/ws/session/<id>`),
attached terminals (`/ws/terminal/<id>`), and relay guests. Rosters
deduplicate by identity and count tabs, so closing one tab does not
drop a person who still has another tab open. Join, leave, tab count,
role, and status (`watching` / `in-session` / `in-terminal`) fan out
on the watch channel and the session socket. A principal receives
presence only for places they can read (`Viewer` and above). `None`
cannot subscribe and receives an empty roster.

The host session page carries classic chrome: WebRTC calls (signaling
on the session socket, media peer to peer; ICE from `GET /ice`), reader
mode over the resolved terminal buffer, request/pass/revoke control
bound to a tab secret, and a prompt-guard banner. A control-holder
submit that the guard flags is halted until an Admin approves or
rejects it. `--desktop-control` lets the holder drive the host machine
through the Admin screen share; `--strict-control` halts every guest
submit for an Admin to confirm.

Sessions start in **agent** mode. An Admin can switch a session to
**chat** mode. Chat lines are persisted per session with a sequence
number, author, role, and timestamp. Chat never writes to the wrapped
CLI PTY. In chat mode the agent runs only when an Admin submits the
composer prompt or promotes a chat line through the signed submit
path. Relay guests may read and, when their guest-link role allows
compose, post chat. They cannot toggle mode or execute.

| Role | Read chat | Post chat | Toggle mode | Submit / promote to agent |
|------|-----------|-----------|-------------|---------------------------|
| Viewer | yes | no | no | no |
| Participant | yes | yes | no | no |
| Editor | yes | yes | no | no in chat mode |
| Admin | yes | yes | yes | yes |
| None | no | no | no | no |

## Plugins

See [plugins.md](plugins.md). Built-in `tandem.activity` plus the
folder plugin `activity-log` demonstrate hooks, tools, panels, and
reload without restarting the server. Admins install Plugin API v1
folders from a local path or git URL. `tandem.domain` is the Domain
Board plugin and writes `DOMAIN.md` for the open place.

## CLI

```
tandem serve                 # foreground host on 127.0.0.1:8787
tandem serve status
tandem serve stop
tandem serve --no-relay      # local only
tandem serve --desktop-control
tandem serve --strict-control
tandem plugin install <folder-or-git-url>
tandem plugin list
tandem machine set --place <id> --host <host> --user <user>
tandem terminal start --place <id>
tandem claude                # classic one-shot session (unchanged)
```

Data directory: `$TANDEM_DATA_DIR` or `~/.tandem/data`.
