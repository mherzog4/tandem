# Roadmap after the Roam foundation

Slice 1 (PR #117) shipped a persistent host, places, inherited things,
identities/invites/RBAC, multi-session CLI workers, a web shell, and a
minimal plugin API. Classic `tandem claude` sessions stay supported.

Slice 2 (PR #118) is merged: classic session chrome on the host session
page — calls, reader mode, pass-control / desktop control, and
prompt-guard UI — with the host RBAC matrix enforced on the WebSocket
and in the UI.

Slice 3 (PR #119) is merged: a live presence roster per place and
session, RBAC-filtered presence events, multi-tab deduplication, and
reconnect catch-up tests against the latency targets in
[latency.md](latency.md).

Slice 4 (PR #120) is merged: Plugin API v1 install from a local folder
or git URL, Admin-only lifecycle mutations with hot reload, and a Domain
Board plugin that reads and writes `DOMAIN.md` inside a place
workspace.

Slice 5 (PR #121) is merged: SSH machine places (inheritable `machine`
things, strict host-key checking) and persistent local or SSH
terminals with attach, detach, resize, reconnect catch-up, presence,
and Admin-only execute.

Slice 6 is implemented: Chat mode. People talk in the session on a
persisted, sequenced chat log. Chat never writes to the wrapped CLI.
The agent runs only when an Admin submits a prompt or promotes a chat
line. Mode switching is Admin-only.

Remaining work, mapped from the gap analysis:

| Milestone | Status | Follow-up |
|-----------|--------|-----------|
| M0 Direction and scaffold | Done | Decision record in README + architecture.md |
| M1 Server, places, persistence | Done | Places survive restart; data dir is 0700 |
| M2 Identity, invites, roles | Done | Permission matrix tests; revoked invites fail closed |
| M3 Live shared state and presence | Done | Live roster per place/session; reconnect catch-up + latency tests |
| M4 Sessions and agent harness | Partial | Wrapped CLI workers, not a native harness (by decision) |
| M5 Multiplayer session UX | Partial | Host session page has calls, reader, pass-control, guard UI, and chat mode; @mentions remain |
| M6 Plugin system | Done | Folder/HTTP/builtin, install from path or git URL, reload/remove |
| M7 Built-in apps as plugins | Partial | Calls live on the host session page; Domain Board ships as `tandem.domain` |
| M8 Machines and remote reach | Done | Relay guest links plus SSH machine places and persistent terminals |
| M9 Packaging and docs | Partial | README/architecture/plugins updated; installer copy later |

Suggested next PRs:

1. @mentions in session chat.
