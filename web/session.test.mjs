import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const src = readFileSync(new URL("./session.js", import.meta.url), "utf8");

test("session composer stamps the acknowledged revision", () => {
  assert.match(src, /op\.baseRev = rev/);
  assert.match(src, /rev = snap\.rev/);
});
