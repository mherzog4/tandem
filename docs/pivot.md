# Pivot decision record

Date: 2026-12-21

Tandem adopts Pi Roam's "small operating system for agents" model —
places, things, roles, a persistent host, plugins — without leaving Go
and without replacing wrapped CLI agents.

## Choices

| Question | Decision |
|----------|----------|
| Rebuild vs fork Pi Roam | Reimplement the model in Tandem (Go) |
| Stack | Keep Go + vanilla JS |
| Agent | Keep wrapping Claude Code, Codex, pi, and any command |
| Reach | Keep the encrypted relay as optional transport |
| Auth | Host-enforced identities, invites, groups, RBAC; guest links remain |
| Core invariant | Default **stakeholder** policy: Participant writes, Admin runs |
| Compatibility | `tandem claude`, rooms, relay guest client unchanged |

## What this is not

- Not a TypeScript/Node rewrite.
- Not a native LLM harness, subagent runtime, or code mode.
- Not a change to the relay's ciphertext-only role.
