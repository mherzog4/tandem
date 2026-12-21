// Unit tests for the guest client's pure helpers and frame crypto.
// Run with: node --test web/
// No browser, no relay — lib.js runs unchanged under Node's WebCrypto.
import test from "node:test";
import assert from "node:assert/strict";
import { createRequire } from "node:module";

const require = createRequire(import.meta.url);
const lib = require("./lib.js");

test("diffOp: pure insert at end", () => {
  assert.deepEqual(lib.diffOp("abc", "abcd", "me"), { author: "me", baseRev: 0, pos: 3, del: 0, ins: "d" });
});

test("diffOp: pure delete in middle", () => {
  assert.deepEqual(lib.diffOp("abcd", "ad", "me"), { author: "me", baseRev: 0, pos: 1, del: 2, ins: "" });
});

test("diffOp: replace in middle", () => {
  assert.deepEqual(lib.diffOp("hello", "hEllo", "me"), { author: "me", baseRev: 0, pos: 1, del: 1, ins: "E" });
});

test("diffOp: code-point aware (emoji)", () => {
  // A single astral emoji is one code point, not two UTF-16 units.
  const op = lib.diffOp("a🙂b", "a🙂🎉b", "me");
  assert.equal(op.pos, 2);
  assert.equal(op.del, 0);
  assert.equal(op.ins, "🎉");
});

test("diffOp: no change yields empty op", () => {
  assert.deepEqual(lib.diffOp("same", "same", "me"), { author: "me", baseRev: 0, pos: 4, del: 0, ins: "" });
});

test("rebase: remote insert before pending shifts pending forward", () => {
  assert.equal(lib.rebase({ pos: 5, del: 0, ins: "x" }, { pos: 2, del: 0, ins: "ab" }).pos, 7);
});

test("rebase: remote delete before pending shifts pending back", () => {
  assert.equal(lib.rebase({ pos: 5, del: 0, ins: "x" }, { pos: 1, del: 2, ins: "" }).pos, 3);
});

test("rebase: remote insert after pending leaves pending put", () => {
  assert.equal(lib.rebase({ pos: 2, del: 0, ins: "x" }, { pos: 5, del: 0, ins: "ab" }).pos, 2);
});

test("rebase: remote delete straddling clamps to remote pos", () => {
  assert.equal(lib.rebase({ pos: 3, del: 0, ins: "x" }, { pos: 1, del: 10, ins: "" }).pos, 1);
});

async function makeKey() {
  const raw = new Uint8Array(32); // deterministic all-zero key for tests
  return crypto.subtle.importKey("raw", raw, "AES-GCM", false, ["encrypt", "decrypt"]);
}

test("sealFrame/openFrame round-trips a control object", async () => {
  const key = await makeKey();
  const frame = await lib.sealFrame(key, lib.FRAME_CTRL, { type: "op", pos: 3 });
  const plain = await lib.openFrame(key, frame.buffer);
  assert.equal(plain[0], lib.FRAME_CTRL);
  assert.deepEqual(JSON.parse(new TextDecoder().decode(plain.slice(1))), { type: "op", pos: 3 });
});

test("openFrame rejects a too-short frame", async () => {
  const key = await makeKey();
  await assert.rejects(() => lib.openFrame(key, new Uint8Array(5).buffer));
});

test("openFrame rejects a tampered ciphertext", async () => {
  const key = await makeKey();
  const frame = await lib.sealFrame(key, lib.FRAME_CTRL, { type: "op" });
  frame[frame.length - 1] ^= 0xff; // flip a tag byte
  await assert.rejects(() => lib.openFrame(key, frame.buffer));
});

test("sessionCaps: viewer reads, calls, and cannot take control", () => {
  const c = lib.sessionCaps("viewer", "stakeholder");
  assert.equal(c.reader, true);
  assert.equal(c.call, true);
  assert.equal(c.compose, false);
  assert.equal(c.requestControl, false);
  assert.equal(c.passControl, false);
  assert.equal(c.guardOverride, false);
  assert.equal(c.submit, false);
  assert.equal(c.terminalRead, true);
  assert.equal(c.terminalInput, false);
  assert.equal(c.machineConfig, false);
  assert.equal(c.chatRead, true);
  assert.equal(c.chatPost, false);
  assert.equal(c.chatMode, false);
  assert.equal(c.chatSend, false);
});

test("sessionCaps: participant requests control; admin passes and overrides", () => {
  const p = lib.sessionCaps("participant", "stakeholder");
  assert.equal(p.requestControl, true);
  assert.equal(p.holdControl, true);
  assert.equal(p.passControl, false);
  assert.equal(p.submit, false);
  assert.equal(p.chatPost, true);
  assert.equal(p.chatMode, false);
  assert.equal(p.chatSend, false);
  const a = lib.sessionCaps("admin", "stakeholder");
  assert.equal(a.passControl, true);
  assert.equal(a.guardOverride, true);
  assert.equal(a.submit, true);
  assert.equal(a.terminalInput, true);
  assert.equal(a.machineConfig, true);
  assert.equal(a.chatMode, true);
  assert.equal(a.chatSend, true);
  const eStake = lib.sessionCaps("editor", "stakeholder");
  assert.equal(eStake.terminalRead, true);
  assert.equal(eStake.terminalStart, false);
  const e = lib.sessionCaps("editor", "open");
  assert.equal(e.submit, true);
  const none = lib.sessionCaps("none", "stakeholder");
  assert.equal(none.read, false);
  assert.equal(none.call, false);
});

test("applySessionOutput resets on replay and ignores stale pty seq", () => {
  let st = lib.applySessionOutput({ bytes: "old", seq: 1 }, { type: "replay", plain: "SNAP", seq: 4 });
  assert.equal(st.bytes, "SNAP");
  assert.equal(st.seq, 4);
  st = lib.applySessionOutput(st, { type: "pty", plain: "DUP", seq: 4 });
  assert.equal(st.bytes, "SNAP");
  st = lib.applySessionOutput(st, { type: "pty", plain: "+LIVE", seq: 5 });
  assert.equal(st.bytes, "SNAP+LIVE");
  assert.equal(st.seq, 5);
});

test("chat rendering escapes author, role, and body", () => {
  const html = lib.renderChatLine({
    id: "m1", seq: 1, author: "<img src=x onerror=alert(1)>",
    role: "participant", body: "<script>alert(1)</script>",
  }, { canSend: true });
  assert.equal(html.includes("<script>"), false);
  assert.equal(html.includes("<img"), false);
  assert.match(html, /&lt;script&gt;/);
  assert.match(html, /Send to Agent/);
  assert.match(html, /data-id="m1"/);
});

test("chatByteLength counts UTF-8 bytes, not UTF-16 units", () => {
  assert.equal(lib.chatByteLength("abc"), 3);
  assert.equal(lib.chatByteLength("あ"), 3);
  assert.equal(lib.chatByteLength("あ".repeat(1500)) > 4096, true);
});

test("applyChatEvent resets on snapshot and ignores stale seq", () => {
  let st = lib.applyChatEvent({ messages: [{ seq: 1, body: "old" }], seq: 1, mode: "agent" }, {
    type: "chat-snapshot", seq: 2, mode: "chat",
    messages: [{ id: "a", seq: 2, author: "Pat", role: "participant", body: "hi" }],
  });
  assert.equal(st.mode, "chat");
  assert.equal(st.seq, 2);
  assert.equal(st.messages.length, 1);
  st = lib.applyChatEvent(st, { type: "chat", seq: 2, message: { seq: 2, body: "dup" } });
  assert.equal(st.messages.length, 1);
  st = lib.applyChatEvent(st, { type: "chat", seq: 3, message: { id: "b", seq: 3, author: "Ed", body: "yo" } });
  assert.equal(st.messages.length, 2);
  assert.equal(st.seq, 3);
});

test("mdToHtml escapes terminal text and renders a heading", () => {
  const html = lib.mdToHtml("# Hello\n<script>alert(1)</script>\n- item");
  assert.match(html, /<h1>Hello<\/h1>/);
  assert.match(html, /&lt;script&gt;/);
  assert.equal(html.includes("<script>"), false);
  assert.match(html, /<li>item<\/li>/);
});
