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
