# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project state

The classic pairing path (`prd.md`, FR1–FR24) still ships. The product is
also a persistent Roam-style host: `tandem serve`, places, things, RBAC,
multi-session workers, plugins, and session chat mode. See
`docs/architecture.md` and `docs/roadmap.md`.

## Stack and layout

**Go** (decided in issue #1): `creack/pty` for PTY wrapping (upterm, the PRD's cited prior art, is Go), trivially static cross-compiled binaries (NFR1), stdlib ed25519 for input signing (FR21). Single Go module `github.com/mherzog4/tandem`:

- `cmd/tandem/` — host CLI (`claude` one-shot wrap, `serve` persistent host)
- `cmd/relay/` — stateless encrypted-frame relay (WebSocket)
- `web/` — guest client, host shell (`roam.html`), local session page
- `internal/serve`, `places`, `access`, `store`, `worker`, `plugin`, `machine`, `term` — host

## Commands

- Build: `go build ./...`
- Test: `go test ./...` (single test: `go test ./path -run TestName`)
- Vet: `go vet ./...`
- Cross-compile check: `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build ./...`

## Core invariant (never violate)

**Guests can write into the prompt, never execute.** Guest keystrokes/dictation go to a shared CRDT Composer buffer — never to the PTY's stdin. Only the host can submit, send interrupts, answer agent permission prompts, or reach the shell. This is a structural guarantee, not UI hiding or key filtering: guest clients must hold no code path that writes to the PTY, and the host daemon validates a host-local signature on all input before writing to stdin (FR21). Any design that gates guest keys by filtering control codes instead of routing them to a separate buffer is explicitly rejected in the PRD (§8.2).

**One sanctioned exception: host-granted control.** The host can pass control (`Ctrl-]`) to one guest browser tab, as in Tuple. That tab then has full control of the agent terminal: keys, xterm mouse reports, and submitting the Composer prompt. The host daemon checks the tab's secret on every message (control binds to a tab commitment, never to a claimed name) and writes only through the host-signed injector; guest clients still hold no PTY code path of their own. Every guest submit key passes the prompt guard (`internal/guard`) first, and a dangerous one is halted for the host to decide. The host's own keys are never blocked. With `--desktop-control`, the holder also drives the host's real mouse and keyboard through the host's screen share (`internal/desktop`), and each typed Enter passes the guard. The host takes control back with `Ctrl-]`, and a leaving guest loses it. See `internal/broker/control.go` and docs/protocol.md.

## Architecture (planned, per PRD §8)

Six components:

1. **Host daemon** (`tandem` CLI) — Rust or Go, single static binary (macOS/Linux; Windows via WSL). Spawns the target agent (Claude Code, Codex CLI, Gemini CLI, Aider, or any command) in a PTY; owns the *only* stdin handle; runs input signature checks and the privacy shutter.
2. **Relay service** — stateless WebSocket forwarder of end-to-end-encrypted frames (sshx model: relay sees ciphertext only). Handles session links, presence, TURN-style traversal.
3. **Guest web client** — browser only, zero install. xterm.js terminal renderer (must handle alternate screen buffers and aggressive TUI repaints), CRDT Composer client (e.g. Yjs), Domain Board canvas, push-to-talk voice capture.
4. **Prompt Composer service** — one CRDT doc per session with per-author attribution. On host submit, the daemon serializes, signs, and writes the buffer to PTY stdin.
5. **Domain extractor** — sidecar LLM watching the transcript; proposes EventStorming-grammar cards (Domain Events, Commands, Actors/Roles, Terms/Rules) with confidence and provenance. Cards are proposals; host confirms; stakeholder wording wins by default.
6. **Context injector** — per-agent adapters. Confirmed cards serialize to `DOMAIN.md` + `domain.yaml` in the target repo; Claude Code adapter injects via hooks/CLAUDE.md include, generic adapter prepends a domain digest at submit time.

Build vs. reuse: transport/relay follows sshx and upterm prior art. The novel work (the moat) is the gated Composer, the context injectors, and the domain extractor — spend effort there.

## Key constraints to preserve while implementing

- Latency: p50 < 100 ms, p95 < 250 ms terminal echo (same continent).
- Terminal fidelity over prettiness — fall back to raw fidelity, never a lossy transformation.
- Sessions survive host network blips (local PTY buffering + replay) and guest refreshes (rejoin restores scrollback).
- Secret redaction for guests on by default (API keys, tokens, .env output), host override.
- v1 non-goals (do not build): guest execution without host-granted control, >3 participants, IDE/GUI sharing, async collaboration, audio as a differentiator.

## Milestone order (PRD §11)

M0: PTY wrap + encrypted relay + read-only guest terminal → M1: gated CRDT Composer with attribution/dictation/host-only submit → M2: Domain Board, `DOMAIN.md` serialization, Claude Code injection → M3: automatic extractor, drift flags, recap/replay. Build in this order; M1 is the demo that sells the product.

<!-- tandem:begin — managed by tandem, do not edit this block -->
@DOMAIN.md

The imported DOMAIN.md is this repository's ubiquitous language,
agreed with the domain experts in Tandem sessions. Name new code
constructs after its terms; where a term carries a `code:` alias,
use the alias in code and the business wording everywhere else.
<!-- tandem:end -->
