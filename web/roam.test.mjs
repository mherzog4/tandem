// Regression checks for the host shell: untrusted place data must not be
// interpolated into HTML, and a workspace-only invitee must still see a tree.
import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const src = readFileSync(new URL("./roam.js", import.meta.url), "utf8");

test("thing kinds and names are not written with innerHTML", () => {
  assert.equal(src.includes('c.innerHTML = "<b>" + th.kind'), false);
  assert.match(src, /title\.textContent = th\.kind/);
});

test("session commands are not written with innerHTML", () => {
  assert.equal(src.includes('card.innerHTML = "<b>Session</b>"'), false);
  assert.match(src, /card\.textContent = "Session/);
});

test("grant subjects are written with textContent", () => {
  assert.equal(src.includes('tr.innerHTML = "<td>" + g.subject'), false);
  assert.match(src, /td\.textContent = text/);
});

test("tree renders visible roots when Global is hidden", () => {
  assert.match(src, /function visibleRoots/);
  assert.match(src, /visibleRoots\(\)\.forEach/);
});

test("place presence is rendered with textContent and here is announced", () => {
  assert.match(src, /presence-snapshot/);
  assert.match(src, /type: "here"/);
  assert.match(src, /name\.textContent = m\.name/);
  assert.equal(src.includes("el.innerHTML = members"), false);
});

test("plugin titles and domain cards are written with textContent", () => {
  assert.match(src, /title\.textContent = \(p\.title \|\| p\.name\)/);
  assert.match(src, /line\.textContent = c\.type/);
  assert.equal(src.includes("d.textContent = (p.title || p.name)"), false);
});

test("admin plugin install posts a path or git URL", () => {
  assert.match(src, /\/api\/plugins\/install/);
  assert.match(src, /raw\.indexOf\(":\/\/"\)/);
  assert.match(src, /plugininstallbtn/);
});

test("plugin panels are requested for the current place", () => {
  assert.match(src, /placeId=/);
  assert.match(src, /\/api\/places\/" \+ encodeURIComponent\(placeId\) \+ "\/domain/);
});

test("plugin panel HTML is rendered in a sandboxed iframe", () => {
  assert.match(src, /frame\.setAttribute\("sandbox", ""\)/);
  assert.match(src, /frame\.srcdoc = out\.html/);
  assert.equal(src.includes("wrap.innerHTML = out.html"), false);
});

test("machine and terminal labels are written with textContent", () => {
  assert.match(src, /heading\.textContent = "SSH machine"/);
  assert.match(src, /info\.textContent = \(target\.user/);
  assert.match(src, /line\.textContent = \(tm\.name/);
  assert.match(src, /\/api\/places\/" \+ encodeURIComponent\(detail\.place\.id\) \+ "\/machine"/);
  assert.match(src, /\/api\/terminals/);
  assert.equal(src.includes("box.innerHTML = \"SSH"), false);
});
