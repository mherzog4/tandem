# Roadmap after the Roam foundation

The first slice ships a persistent host, places, inherited things,
identities/invites/RBAC, multi-session CLI workers, a web shell, and a
minimal plugin API. Classic `tandem claude` sessions stay supported.

Remaining work, mapped from the gap analysis:

| Milestone | Status | Follow-up |
|-----------|--------|-----------|
| M0 Direction and scaffold | Done in this change | Decision record in README + architecture.md |
| M1 Server, places, persistence | Done | Places survive restart; data dir is 0700 |
| M2 Identity, invites, roles | Done | Permission matrix tests; revoked invites fail closed |
| M3 Live shared state and presence | Partial | Local WS + watch channel; richer presence/latency work remains |
| M4 Sessions and agent harness | Partial | Wrapped CLI workers, not a native harness (by decision) |
| M5 Multiplayer session UX | Partial | Roles gate compose/submit; chat mode and @mentions remain |
| M6 Plugin system | Partial | Folder/HTTP/builtin + reload; npm/git install remains |
| M7 Built-in apps as plugins | Partial | Domain Board still a session feature; port calls/recording next |
| M8 Machines and remote reach | Partial | Relay guest links work; SSH machines remain |
| M9 Packaging and docs | Partial | README/architecture/plugins updated; installer copy later |

Suggested next PRs:

1. Port classic session chrome (calls, reader mode, pass-control, prompt
   guard UI) into the host session page.
2. Live presence roster per place and reconnect catch-up tests against
   the latency targets in [latency.md](latency.md).
3. Plugin install from a folder path or git URL, plus a Domain Board
   plugin that writes `DOMAIN.md`.
4. SSH machine places and persistent terminals.
5. Chat mode: people talk in the session; the wrapped agent runs only
   when an Admin submits.
