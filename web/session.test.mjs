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
