import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const src = readFileSync(new URL("./terminal.js", import.meta.url), "utf8");

test("terminal input and resize are gated by sessionCaps", () => {
  assert.match(src, /TandemLib\.sessionCaps/);
  assert.match(src, /caps\.terminalInput/);
  assert.match(src, /caps\.terminalResize/);
  assert.match(src, /term\.options\.disableStdin = !caps\.terminalInput/);
});

test("terminal reconnect resets on replay and ignores stale seq", () => {
  assert.match(src, /msg\.type === "replay"/);
  assert.match(src, /seq <= lastSeq/);
  assert.match(src, /\/ws\/terminal\//);
});

test("attached names are written with textContent", () => {
  assert.match(src, /rosterEl\.textContent/);
  assert.equal(src.includes("rosterEl.innerHTML"), false);
});

test("terminal output is decoded as bytes so UTF-8 survives", () => {
  assert.match(src, /new Uint8Array/);
  assert.match(src, /term\.write\(decodeOutput\(msg\)\)/);
  assert.equal(src.includes("term.write(plain)"), false);
  const bin = Buffer.from("café", "utf8").toString("base64");
  const raw = Buffer.from(bin, "base64");
  assert.equal(raw.toString("utf8"), "café");
  assert.notEqual(raw.toString("binary"), "café");
});

test("hello applies PTY cols and rows before resize", () => {
  assert.match(src, /syncSize\(msg\.cols, msg\.rows\)/);
  assert.match(src, /term\.resize\(cols, rows\)/);
});
