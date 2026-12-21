# Tandem wire protocol and the gated-input guarantee

The product's core invariant (FR6/FR8/FR21): **guests can write into the
prompt, never execute.** This is enforced structurally at three layers,
not by hiding UI.

## Layer 1 — topology (relay)

The relay is a star. Guest WebSocket frames are forwarded to the host
only; guests cannot reach each other or loop frames back. Binary frames
are opaque ciphertext to the relay (see `internal/e2e`): a compromised
relay can drop or replay ciphertext but cannot forge a frame that
decrypts.

Session resume requires the host's resume token, which only the host
ever receives; a guest's join URL (or a leaked session ID) grants no
host powers.

With `--allow a@x.com,…` the host registers an email guest list at the
relay (a plaintext `allowlist` instruction — the relay must read it to
enforce it, and it is re-sent on every reconnect). Joins with a
non-matching email are rejected before the WebSocket upgrade. The
email is claimed, not verified: anyone holding the full join link and
an invited address can enter. True verification (emailed magic links)
needs mail infrastructure and is deferred to team plans (FR22).

## Layer 2 — cryptography (e2e)

Every frame is sealed with AES-256-GCM under the per-session key carried
in the join link's URL fragment. The host drops any inbound frame that
fails authenticated decryption. What the relay sees is never
interpretable; what the host interprets is always authenticated.

## Layer 3 — the host message allowlist (broker)

All decrypted guest traffic lands in `internal/broker.handle`, which is
the complete set of things a guest can say. Sealed plaintext carries a
1-byte envelope:

| Kind | Byte | Direction | Meaning |
|------|------|-----------|---------|
| `FramePTY` | 0x00 | host → guest | raw terminal output |
| `FrameCtrl` | 0x01 | both | JSON control message |
| `FrameReplay` | 0x02 | host → guest | scrollback snapshot (reset + render) |

Guest → host messages must be `FrameCtrl` JSON with one of these types —
anything else is dropped and counted (`Broker.Dropped`):

| Type | Fields | Effect |
|------|--------|--------|
| `op` | `op: {author, baseRev, pos, del, ins}` | edit the Composer document (positions clamped, inserts capped at 16 KiB, document capped at 256 KiB) |
| `chat` | `author, text` | host sessions only: persist a chat line (trimmed, ≤4 KiB). Never writes the PTY. Classic one-shot sessions drop this type |
| `undo` | `author` | revert that author's latest surviving insert |
| `cursor` | `author, pos` | rebroadcast caret position to all clients |
| `highlight` | `author, x, y` | rebroadcast pointer ring (coordinates clamped to [0,1]) |
| `react` | `author, emoji` | rebroadcast emoji reaction (≤8 runes, rendered as text) |
| `ping` | `t` | echoed as `pong` by the hostlink read loop (latency probe) |
| `hello` | `author, token` | announce this tab's control commitment: `token` = hex SHA-256 of a random tab secret (≤16 tabs kept) |
| `submit` | `author, token` | request a submit; honored only if `token` is the preimage of the commitment the host granted control to |
| `keys` | `author, token, text` | raw terminal input from the tab holding control (≤4 KiB); submit keys pass the guard first |
| `desk` | `author, token, text` | one desktop input event as JSON (`move`/`down`/`up`/`wheel`/`key`, positions as 0–1 fractions, ≤512 B) from the tab holding control; only with `--desktop-control` |
| `rtc` | `token, to, text` | call signaling (SDP/ICE, ≤16 KiB). `token` must open a registered commitment; it is rebroadcast as `rtc {from, author, to, signal}` with the registered tab ID and name, never the secret |

There is no guest message that writes to the PTY. The PTY's stdin has
exactly one writer: the host daemon's own terminal passthrough
(`internal/ptywrap`), plus the host-signed injector used for mirror and
`--no-mirror` fallback input. Guest-originated `FramePTY` frames are
explicitly dropped by the broker.

Host → guest control messages: `resize`, `shutter`, `pong`,
`composer-op`, `composer-snapshot`, `cursor`, `control` (`id` = granted
commitment or `""`, `author`), `halted` (`author, reason`), `rtc`,
`submitted` (per-author
stats after a flush), plus relay-originated plaintext presence events
(`{type:"presence", event:"join"|"leave", name}`) on text frames.

## The submit path (FR8/FR21)

In the default live-mirror mode, guest Composer edits are rendered into
the engineer's visible input line as signed raw keystrokes. The engineer
then submits with normal terminal Enter. That Enter is not network input:
it comes from the host's own keyboard through the PTY passthrough. After
the Enter reaches the PTY, the daemon flushes the Composer state,
records authorship, and broadcasts the submitted event.

With `--no-mirror`, there is no visible input-line preview. In that
fallback mode `Ctrl-]` on the host terminal flushes the Composer: the
daemon signs the buffer with a per-session in-memory Ed25519 key
(`internal/signer`), and `ptywrap.Injector` verifies signature and a
strictly increasing sequence number before writing to the PTY (as a
bracketed paste + carriage return). Forged, tampered, or replayed
submissions are logged and dropped.

The signing key never leaves the host process.

## Host-granted control

The host can pass control to one guest tab with `Ctrl-]` (live-mirror
mode), cycling through announced tabs and back to the host. Display
names are claimed, so control binds to a tab, not a name:

1. On its first `control` message, each tab sends `hello` with the hex
   SHA-256 of a 32-byte random secret that it never shows.
2. The host grants a commitment and broadcasts `control {id, author}`.
   Every guest learns the hash; none learns the secret.
3. The tab with control sends `submit` (run the shared prompt) or `keys`
   (raw terminal input: keystrokes and xterm mouse reports, ≤4 KiB) with
   the secret. The relay forwards guest frames to the host only (Layer 1),
   so no other guest ever sees it.
4. The broker hashes the secret and compares it to the granted
   commitment. On a match it calls the host daemon, which writes to the
   PTY only through the host-signed injector. Guest clients still have no
   path to the PTY of their own.

Control is full control of the agent terminal: slash menus, permission
prompts, Ctrl-C, and the shell. `Ctrl-]` again returns control to the
host, a guest's `leave` presence event revokes it, and the host's own
keyboard keeps working throughout.

### Desktop control (`--desktop-control`)

The host tab's `hello` carries the host capability in `text`; the broker
then names that tab in every `control` message as `desktop`. The holder's
client sends `desk` events only from that tab's screen-share tile. The
host daemon validates each event (`desktop.Parse`: known type, positions
in range, a key from a fixed table) and hands it to the OS helper
(`osascript` JXA on macOS, `xdotool` on X11, or `TANDEM_DESKTOP_HELPER`).
Each submit key-down (Enter, or Ctrl-J/M/O/X) passes the guard with the
text typed since the last one. With `--strict-control`, mouse buttons and
Ctrl/Alt/Meta shortcuts are halted, since the guard can't read their effect. A hand-off or a leave releases held buttons.

### The prompt guard (`internal/guard`)

Every guest-originated submit passes the guard before its submit key is
written: `submit`, each Enter, Ctrl-J, Ctrl-O, Ctrl-X, Ctrl-Z, or Shift-Tab
(which switches Claude Code's permission mode) in `keys` (an
escape sequence never covers a control byte, see `guard.EscLen`).
Escape sequences are deny-by-default: only arrows and Home/End (with a
modifier), editing and function keys with exact `CSI n ~` codes, F1-F4,
focus and mouse reports, and Alt+B/F/D/Backspace pass unchecked; every other
sequence (Shift-Tab, keypad Enter, modifyOtherKeys, kitty keys) is
submit-class. A sequence split across bursts (up to 32 bytes, from
the same guest) is carried and scanned whole, each
Enter in `desk`, and, while an approval prompt is
on screen, the keys that answer it (`1`-`3`, `y`, `a`; escape sequences
and X10 mouse bytes are skipped). The text checked is the Composer text
(live-mirror mode), the guest's typed line since its last Enter
(`guard.LineBuf`), and the screen tail since the last answer if it looks
like an approval prompt. Rules (local regexes) always run; an LLM layer
runs when `ANTHROPIC_API_KEY` is set, with a 4 s limit, and halts on error
(fail closed); only an exact `SAFE` answer passes, and `<input>` tags are
stripped from guest text first. While the privacy shutter is on, the guard
can't see the screen, so every guest submit is halted. On the desktop, a
paste shortcut (Ctrl/Cmd+V) is halted: it pastes the host's clipboard,
which the guard can't read. `--strict-control` halts every guest submit. A danger verdict drops the submit key and the
rest of that burst, rings the host bell, sets the title, and broadcasts
`halted {author, reason}`. The text stays in the input line for the host
to judge. The host's own keys are never classified or blocked.

## Host session socket

Signed-in browsers talk to `tandem serve` on `/ws/session/<id>` with
plaintext JSON (the host already authenticated the bearer token). After
`hello {role, caps, chrome}`, a tab announces `hello {token}` where
`token` is SHA-256 of its secret. Later messages prove the tab with the
secret:

| Type | Who | Effect |
|------|-----|--------|
| `rtc` | Viewer+ | call signaling, same tab-secret check as classic `rtc` |
| `control-request` | Participant+ | ask Admin for control |
| `control-pass` / `control-revoke` / `control-deny` | Admin | grant, cycle, take back, or deny |
| `submit` / `keys` / `desk` | Admin, or the tab holding control | guarded when the sender is a control holder; blocked for non-Admin in chat mode |
| `guard-approve` / `guard-reject` | Admin | run or dismiss a halted guest submit |
| `chat` | Participant+ | persist and broadcast a chat line; never writes the PTY |
| `chat-mode` | Admin | switch `agent` ↔ `chat` |
| `chat-send` | Admin | promote a stored chat line through the signed submit path |
| `ping` | Viewer+ | echoed as `pong` (host-session latency probe) |

The host fans `rtc`, `control`, `chrome`, `halted`, `presence`,
`chat`, `chat-snapshot`, and `chat-mode` to local pages and, when a
relay link is attached, to classic guests. Classic guest frames stay
on the encrypted allowlist above. Host sessions add `chat` to that
allowlist; classic one-shot sessions still drop it. Relay guests
cannot send `chat-mode` or `chat-send`, and in chat mode their
`submit` / `keys` / `desk` frames are ignored.

Session `hello` includes `presence` (session + place rosters), the
current PTY `seq`, the session `mode`, and `chatSeq`. After `hello`
the host sends `chat-snapshot {mode, seq, messages}`. A reconnecting
client replaces its chat log from the snapshot and ignores live
`chat` frames whose `seq` is not newer. Relay guest snapshots keep
the newest lines that fit in 1 MiB so a join cannot exceed the
relay frame limit. Signed-in pages can also read the full log from
`GET /api/sessions/<id>/chat` after a host restart. Replay and `pty` events carry
`seq`. A reconnecting client resets on `replay` and ignores `pty`
frames whose `seq` is not newer.

The session socket rejects a browser `Origin` whose host does not
match the request host, matching the terminal socket.

| Role | Read chat | Post chat | Toggle mode | Submit in chat mode |
|------|-----------|-----------|-------------|---------------------|
| Viewer | yes | no | no | no |
| Participant | yes | yes | no | no |
| Editor | yes | yes | no | no |
| Admin | yes | yes | yes | yes |
| None | no | no | no | no |
| Relay guest | per guest-link read | per guest-link compose | no | no |

Watch socket `/ws` (Viewer+ on at least one place):

| Type | Direction | Effect |
|------|-----------|--------|
| `here` | client → host | announce the place this tab is viewing; ignored if the caller cannot read it |
| `ping` | client → host | echoed as `pong` |
| `presence-snapshot` | host → client | RBAC-filtered rosters for readable places, sessions, and terminals |

`GET /api/places/<id>/presence` and `GET /api/sessions/<id>/presence`
return the same roster. Callers with `None` receive 403.

## Host terminal socket

Signed-in browsers attach to a persistent place terminal on
`/ws/terminal/<id>`. After `hello {role, caps, seq, presence}`, the
host sends `replay` then live `pty` frames with the same sequence
rules as the session socket. Detach closes the socket; the PTY keeps
running.

| Type | Who | Effect |
|------|-----|--------|
| `keys` | Admin | write bytes to the local or SSH PTY |
| `resize` | Admin | change PTY window size |
| `ping` | Viewer+ | echoed as `pong` |

Viewer, Participant, and Editor may read output and presence. They
cannot send `keys` or `resize`. Guests have no host bearer token and
cannot open this socket. The socket also rejects a browser `Origin`
whose host does not match the request host.

Admin `keys` are network-derived. Local terminals sign each burst
in-process and write only through the PTY injector, matching the
host-session signed path. SSH terminals sign and verify the same
burst in-process, then write to the host-owned SSH stdin. The signing
key never leaves the host. Guests have no path to either writer.

SSH identity and known_hosts paths are Admin-only on
`/api/places/<id>/machine` and in thing listings. An explicit `None`
grant on the machine thing hides the target.

## Stable rooms

`/ws/host?room=<claim>` places the session at `room.ID(claim)` (the first
16 bytes of SHA-256, base64url). The relay stores nothing: it re-derives
the ID on each connect, so only the claim's holder can host the room. A
second live host is refused with 409. An owner who returns during the
grace period takes the session back. `GET /live/<id>` returns 200 while
a session exists, so a guest page opened early can wait. The room key is
saved beside the claim on the host and rides the `#` fragment as usual.

## Adversarial coverage

`internal/broker/broker_test.go` exercises: fake `submit`/`exec` types,
malformed JSON, anonymous ops, guest-sent PTY frames, oversized
inserts. `internal/hostlink/hostlink_test.go` covers forged (unsealed)
frames; `internal/relay/relay_test.go` covers guest→guest isolation,
wrong-token resume hijack attempts, and the participant cap.
