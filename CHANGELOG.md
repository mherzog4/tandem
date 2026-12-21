# Changelog

All notable changes are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project
aims for [Semantic Versioning](https://semver.org/).

## [Unreleased]

### Added
- **Persistent host (`tandem serve`).** Places tree (Global → workspace →
  session), inherited things with child override/disable, durable state in
  `~/.tandem/data`, and a web shell for navigating places and sessions.
- **Identities, invites, groups, and RBAC** enforced on the host. Invites
  redeem without an account. Default stakeholder policy keeps Participant
  compose-only. Anonymous relay guest links still work.
- **Multi-session workers.** Several wrapped CLI agents run at once, each
  in its own PTY, with live reconnect and optional relay guest links.
- **Plugin API v1.** Folder process plugins, HTTP plugins, in-process
  builtins, and hot reload. Ships `tandem.activity` and `activity-log`.
- **Host session chrome.** The persistent session page now has calls,
  reader mode, request/pass/revoke control (and optional desktop
  control), and prompt-guard approve/reject. Viewer/Participant/Editor/
  Admin/None are enforced on the socket and in the UI.
- **Live presence roster.** The host shell and session page show who is
  in a place or session, with tab counts, roles, and guest-link
  visitors. Presence is RBAC-filtered; multi-tab close does not drop a
  user who still has another tab open.
- **Reconnect catch-up.** Host session sockets replay sequenced
  scrollback; clients reset on replay and ignore stale frames. Tests
  assert catch-up under active PTY output and the FR3 latency budget.
- **Plugin install.** Admins install Plugin API v1 plugins from a local
  folder or git URL, then list, enable, disable, reload, and remove
  them with hot reload. Manifests are validated strictly; install paths
  stay inside the host plugin directory; git URLs reject flag injection
  and unsafe schemes.
- **Domain Board plugin.** Built-in `tandem.domain` renders a place
  Domain Board and writes `DOMAIN.md` in the place workspace. Viewers
  read; Editors and Admins mutate; `None` has no access. Classic
  `tandem claude` Domain Board and relay guest links stay unchanged.
- **SSH machine places.** An inheritable `machine` thing stores an SSH
  target with strict host-key checking. Admin-only configuration;
  non-Admins never see identity or known_hosts paths.
- **Persistent terminals.** Local and SSH PTYs bound to a place survive
  browser disconnects. Attach, detach, resize, reconnect catch-up, and
  presence are on `/ws/terminal/<id>`. Only Admin may execute.
- **Chat mode.** Host sessions can switch to chat: people talk on a
  persisted, sequenced log with reconnect catch-up. Chat never writes
  the wrapped CLI. Only Admin toggles mode or submits/promotes a line
  to the agent. Viewer reads; Participant and Editor post; None has
  no access. Relay guests follow the guest-link role and cannot
  execute.

## [0.6.0] — 2026-12-18

### Added
- **Pass control (`Ctrl-]`).** The host hands one guest tab full control of the
  agent terminal (every key and xterm mouse report) plus a ▶ run button for
  the shared prompt, then takes it back. Control binds to a per-tab secret
  commitment, not the claimed name, and all input still goes through the
  host's signing chokepoint.
- **Desktop control (`--desktop-control`).** The guest holding control
  drives the host's real mouse and keyboard through the host's screen
  share: macOS through the built-in `osascript` (Accessibility
  permission), Linux through `xdotool`, or any `TANDEM_DESKTOP_HELPER`.
  Only the host's own tab (proved by the host link) is the desktop, and
  each typed Enter passes the prompt guard.
- **`--strict-control`.** Halts every guest submit for the host to confirm.
- **Prompt guard.** Every guest submit (▶ run, Enter under control, and
  approval-prompt answers) passes local danger rules, plus an optional LLM
  classifier with `ANTHROPIC_API_KEY` (fails closed). Ctrl-J, Ctrl-O, and
  Ctrl-X count as submit keys, and malformed escape sequences cannot hide
  one. Quote- and backslash-split words are normalized. A dangerous one is halted: the key is
  dropped and the host decides. The host also gets a `⚠ risky prompt` title
  warning. The host's own Enter is never blocked.
- **Calls: voice, webcam, screen share.** Peer-to-peer WebRTC (DTLS-SRTP)
  with perfect negotiation, so cameras and screens come and go mid-call.
  Screen shares go up to 5K and keep resolution under congestion. The host
  broker forwards only sealed signaling, stamped with the sender's verified
  tab, so nobody can speak or share as another participant. Relay operators
  can add TURN servers with `TANDEM_ICE_SERVERS`.
- **Stable room links.** `tandem room NAME` prints a permanent link for Slack
  or a calendar invite; `tandem --room NAME <agent>` hosts it. The relay
  derives the room ID from a claim secret that only the host holds. Guests
  who open the link early wait and join when the host starts.
- **Triggers.** Host-installed scripts at `~/.tandem/triggers/<pack>/<event>`
  run on `session-started`, `guest-joined`, `guest-left`, and `session-ended`.
  The join link (which carries the session key) is never passed to them.
- **Host-side reactions.** Guest emoji reactions flash in the host's terminal
  title; guest text is stripped of control characters first.
- **pi** is detected as an AGENTS.md-compatible agent.

### Changed
- **Native Enter submit in live mirror mode.** Guest text still mirrors into the
  engineer's prompt through signed keystrokes, but the engineer now runs the
  visible line with normal Enter instead of `Ctrl-]`. `Ctrl-]` remains the
  `--no-mirror` fallback submit path.

### Security
- **Control tabs are bound to relay connections.** The host asks the relay
  to tag each guest frame with its connection, so a guest gets one control
  tab per connection, a tab's secret works only on its own connection, and
  a guest who claims another's name can't drop their tab by leaving. Update
  the relay to get this; an older relay keeps the name-based behavior.
- **Prompt guard hardening.** Shift-Tab, Ctrl-Z, keypad Enter, and kitty or
  modifyOtherKeys encodings count as submit keys; unknown escape sequences
  are checked by default, and sequences split across messages are scanned
  whole. The privacy shutter halts guest submits, desktop paste is halted,
  and the LLM classifier can't be prompt-injected through `<input>` tags.

### Fixed
- **Desktop helper exit.** `--desktop-control` sessions no longer hang on exit
  on macOS.
- **CI lint** uses golangci-lint v2.16.0, which supports Go 1.27.

## [0.5.0] — 2026-07-12

### Added
- **AGENTS.md injection adapter.** Codex, Cursor, Amp, opencode, and Factory
  now auto-inject the domain model via a managed `AGENTS.md` block pointing at
  `DOMAIN.md`, instead of the per-prompt prepend digest.
- **Reprint-link hotkey (`Ctrl-^`)** re-copies the join link to the clipboard
  once the agent's TUI has hidden it.
- **Title-bar presence**: the terminal title shows the sharing state and live
  guest count.
- **`tandem doctor`**: preflight checks for relay reachability, a controlling
  terminal, and clipboard/paste notes.
- **Homebrew install** via a formula in `HomebrewFormula/tandem.rb`, refreshed
  on each release.

### Changed
- Running `tandem` with no command prints a short quickstart instead of a bare
  usage line.

## [0.4.0] — 2026-07-12

### Added
- **Join approval (waiting room), `--approve`.** Holds each guest until the
  engineer admits it with `Ctrl-G`, defending against leaked links. Guests
  see a "waiting to be admitted" overlay until let in.
- **Go fuzz targets** for the untrusted-input surfaces: composer OT apply,
  redaction, e2e frame open/seal, and the broker message allowlist.
- **CI security gates**: gofmt check, golangci-lint, govulncheck, and a
  Dependabot config.
- **Web-client unit tests** (Node's test runner) over the guest client's
  frame crypto, Jupiter rebase, and input diff, run in CI.

### Changed
- The guest client's pure helpers now live in `web/lib.js` (loaded before
  `app.js`) so they can be tested outside the browser. No behavior change.

## [0.3.0] — 2026-07-12

### Added
- **Guest reader mode.** A "📖 reader" toggle renders the agent's output as
  clean, larger markdown instead of raw ANSI, reading xterm's already-resolved
  screen buffer so TUI repaints are settled. Targets stakeholder intimidation.
- **Guest onboarding overlay.** First-join card explaining the compose-only
  model (you type the prompt, the engineer runs it, you can't break anything);
  dismissal is remembered.
- **Turn-state chip.** Shows whose turn it is — your turn / engineer reviewing /
  engineer ran it — derived from the composer doc with no new protocol frame.
- **Presence roster.** The bar shows who is connected (an always-present
  engineer chip plus a colored chip per guest). The relay sends a roster
  snapshot to each newcomer so late joiners see incumbents.
- **Mobile-responsive guest layout.** On narrow screens the terminal stacks
  over the composer, the bar wraps, and the board goes full-width.

## [0.2.1] — 2026-07-12

### Fixed
- Mirror preview and Ctrl-] run now use raw keystrokes instead of bracketed
  paste, so the guest's text and the run render cleanly on every agent
  (plain shells no longer show `…~` marker cruft). `--no-mirror` still uses
  bracketed-paste submit for multi-line prompts.

## [0.2.0] — 2026-07-12

### Changed
- **Live mirroring is now the default.** The guest's Composer text appears live
  in the engineer's agent prompt; the engineer reviews and presses `Ctrl-]` to
  run it. Guests still cannot execute. `--no-mirror` restores the
  compose-then-submit model. Cleanest on Claude Code; plain shells show
  bracketed-paste marker cruft (use `--no-mirror`).
- Guest Composer UI relabeled to explain the model and confirm when the
  engineer runs a prompt.

## [0.1.2] — 2026-07-12

### Added
- `tandem <agent>` now auto-copies the guest link to your clipboard and pauses
  ("press Enter to launch…") so you can share it before the agent's full-screen
  TUI hides it. `--no-wait` skips the pause.

## [0.1.1] — 2026-07-12

### Added
- Auto-detection for all major terminal coding agents (Factory `droid`,
  `cursor-agent`, `amp`, `opencode`, `goose`, `crush`, `qwen`, and more) with
  the domain-digest prepend tier; `TANDEM_PREPEND_AGENTS` registers new ones
  without a code change.

## [0.1.0] — 2026-07-12

First public release.

### Added
- **Shared terminal (M0):** host CLI wraps any command in a PTY; stateless
  encrypted relay; browser guest client; reconnect resilience; privacy
  shutter; latency instrumentation.
- **Gated Composer (M1):** host-authoritative CRDT/OT prompt buffer with
  per-author attribution; guest input structurally cannot reach stdin;
  Ed25519-signed host-only submit; live mirroring; dictation; pointing and
  reactions; secret redaction.
- **Domain Board (M2):** four EventStorming card types with drag ordering;
  host-confirmed cards serialized to `DOMAIN.md` / `domain.yaml`; Claude Code
  context injection; cross-session board preload; recording consent and email
  allowlist.
- **Extractor & replay (M3):** LLM extractor proposing cards from the
  transcript; vocabulary-drift flags; post-session recap; asciinema-format
  recording with a synced replay player.
- **Deployment:** Dockerfile + Railway config; public relay with TLS; zero-
  config host connect (`tandem claude`); public-endpoint hardening (session
  cap, per-IP rate limit, dead-peer reaping); local `scripts/release.sh`.

[Unreleased]: https://github.com/mherzog4/tandem/compare/v0.6.0...HEAD
[0.6.0]: https://github.com/mherzog4/tandem/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/mherzog4/tandem/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/mherzog4/tandem/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/mherzog4/tandem/compare/v0.2.1...v0.3.0
[0.2.1]: https://github.com/mherzog4/tandem/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/mherzog4/tandem/compare/v0.1.2...v0.2.0
[0.1.2]: https://github.com/mherzog4/tandem/compare/v0.1.1...v0.1.2
[0.1.1]: https://github.com/mherzog4/tandem/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/mherzog4/tandem/releases/tag/v0.1.0
