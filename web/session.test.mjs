import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const src = readFileSync(new URL("./session.js", import.meta.url), "utf8");
const html = readFileSync(new URL("./session.html", import.meta.url), "utf8");

test("session composer stamps the acknowledged revision", () => {
  assert.match(src, /op\.baseRev = rev/);
  assert.match(src, /rev = snap\.rev/);
});

test("session page ships reader, call, control, and guard chrome", () => {
  for (const id of ["readertoggle", "voicebtn", "cambtn", "screenbtn", "guardbar", "reqctl", "passctl", "takectl", "guardapprove"]) {
    assert.match(html, new RegExp(`id="${id}"`));
  }
});

test("session page ships chat mode chrome", () => {
  for (const id of ["modebadge", "modetoggle", "chatlog", "chatinput", "chatsendbtn", "sendagent"]) {
    assert.match(html, new RegExp(`id="${id}"`));
  }
  assert.match(src, /caps\.chatPost/);
  assert.match(src, /caps\.chatMode/);
  assert.match(src, /caps\.chatSend/);
  assert.match(src, /TandemLib\.renderChatLine/);
  assert.match(src, /TandemLib\.applyChatEvent/);
  assert.match(src, /type: "chat"/);
  assert.match(src, /type: "chat-mode"/);
  assert.match(src, /type: "chat-send"/);
  assert.match(src, /loadSavedChat/);
  assert.match(src, /chatByteLength/);
  assert.equal(src.includes("chatLog.innerHTML = chatState.messages.map"), true);
  assert.equal(src.includes("chatbody\").textContent"), false);
});

test("session chrome is gated by sessionCaps", () => {
  assert.match(src, /TandemLib\.sessionCaps/);
  assert.match(src, /caps\.reader/);
  assert.match(src, /caps\.call/);
  assert.match(src, /caps\.requestControl/);
  assert.match(src, /caps\.passControl/);
  assert.match(src, /caps\.guardOverride/);
});

test("reader mode renders through the escaping markdown helper", () => {
  assert.match(src, /TandemLib\.mdToHtml/);
  assert.equal(src.includes("readerMd.innerHTML = lines"), false);
});

test("control submit and keys carry the tab secret", () => {
  assert.match(src, /type: "submit", token: ctlSecret/);
  assert.match(src, /token: ctlSecret, author: name/);
});

test("a chrome snapshot without halt clears the stale guard banner", () => {
  assert.match(src, /if \(!c\.halt\) chrome\.halt = null/);
  assert.match(src, /guard-cleared/);
  assert.match(src, /statusEl\.textContent = "live"/);
});

test("session chrome still connects when SubtleCrypto is unavailable", () => {
  assert.match(src, /canProve/);
  assert.match(src, /calls and control need HTTPS/);
});

test("control requests match the local tab id", () => {
  assert.match(src, /r\.tab === myTab/);
});

test("guard approve and reject send the halt id", () => {
  assert.match(src, /guard-approve", id: chrome\.halt/);
  assert.match(src, /guard-reject", id: chrome\.halt/);
});

test("reconnect resets the terminal on replay and tracks seq", () => {
  assert.match(src, /if \(msg\.type === "replay"\) term\.reset\(\)/);
  assert.match(src, /seq <= lastSeq/);
  assert.match(html, /id="roster"/);
  assert.match(src, /c\.type === "presence"/);
});
