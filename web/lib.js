// Framework-free helpers shared by the guest client (app.js) and its unit
// tests (lib.test.mjs). No DOM or app state here — only pure functions and
// the AES-256-GCM frame crypto — so they run identically in the browser
// and under node:test. Exposed on globalThis for both loaders.
(function (root) {
  "use strict";

  const FRAME_PTY = 0x00;
  const FRAME_CTRL = 0x01;
  const FRAME_REPLAY = 0x02; // reset terminal, then render scrollback snapshot

  function b64urlDecode(s) {
    s = s.replace(/-/g, "+").replace(/_/g, "/");
    while (s.length % 4) s += "=";
    const bin = atob(s);
    const out = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out;
  }

  async function importKey(keyB64) {
    return crypto.subtle.importKey("raw", b64urlDecode(keyB64), "AES-GCM", false, ["decrypt", "encrypt"]);
  }

  async function sealFrame(key, kind, obj) {
    const body = new TextEncoder().encode(JSON.stringify(obj));
    const plain = new Uint8Array(1 + body.length);
    plain[0] = kind;
    plain.set(body, 1);
    const iv = crypto.getRandomValues(new Uint8Array(12));
    const ct = new Uint8Array(await crypto.subtle.encrypt({ name: "AES-GCM", iv }, key, plain));
    const frame = new Uint8Array(12 + ct.length);
    frame.set(iv, 0);
    frame.set(ct, 12);
    return frame;
  }

  async function openFrame(key, buf) {
    const data = new Uint8Array(buf);
    if (data.length < 13) throw new Error("frame too short");
    const iv = data.slice(0, 12);
    const ct = data.slice(12);
    const plain = await crypto.subtle.decrypt({ name: "AES-GCM", iv }, key, ct);
    return new Uint8Array(plain);
  }

  // rebase shifts a pending local op past a remote op that was applied
  // first (Jupiter model): if the remote deletion sat before us, slide our
  // position back; if a remote insert landed at or before us, slide forward.
  function rebase(pending, remote) {
    const insLen = Array.from(remote.ins || "").length;
    if (remote.del > 0 && pending.pos > remote.pos) {
      pending.pos = Math.max(remote.pos, pending.pos - remote.del);
    }
    if (insLen && remote.pos <= pending.pos) pending.pos += insLen;
    return pending;
  }

  // diffOp reduces an edit (oldStr -> newStr) to a single {pos,del,ins} op
  // by matching the common prefix and suffix. Code-point based to match the
  // host's rune indexing.
  function diffOp(oldStr, newStr, author) {
    const a = Array.from(oldStr), b = Array.from(newStr);
    let s = 0;
    while (s < a.length && s < b.length && a[s] === b[s]) s++;
    let e = 0;
    while (e < a.length - s && e < b.length - s && a[a.length - 1 - e] === b[b.length - 1 - e]) e++;
    return { author, baseRev: 0, pos: s, del: a.length - s - e, ins: b.slice(s, b.length - e).join("") };
  }

  // sessionCaps mirrors internal/serve.CapsFor: the host-session chrome
  // matrix. Viewer reads, uses reader mode, and may join a call.
  // Participant/Editor request and hold control. Only Admin passes
  // control or overrides a prompt-guard halt. Stakeholder submit stays
  // with Admin; open policy also lets Editor run.
  function sessionCaps(role, policy) {
    policy = policy || "stakeholder";
    const rank = { admin: 4, editor: 3, participant: 2, viewer: 1 }[role] || 0;
    const read = rank >= 1;
    const compose = rank >= 2;
    const admin = role === "admin";
    const submit = policy === "open" ? rank >= 3 : admin;
    return {
      read, reader: read, call: read, compose,
      requestControl: compose && !admin,
      holdControl: compose,
      passControl: admin,
      guardOverride: admin,
      submit, keys: submit,
    terminalRead: read,
    terminalInput: admin,
    terminalResize: admin,
    terminalStart: admin,
    terminalStop: admin,
    machineConfig: admin,
    chatRead: read,
    chatPost: compose,
    chatMode: admin,
    chatSend: admin,
    };
  }

  function chatByteLength(s) {
    return new TextEncoder().encode(String(s || "")).length;
  }

  function escapeHtml(s) {
    return String(s == null ? "" : s)
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&#39;");
  }

  // applyChatEvent reconstructs the in-session chat log from snapshot
  // and live chat frames. Snapshot replaces; a live line whose seq is
  // not newer is ignored so reconnect catch-up cannot duplicate.
  function applyChatEvent(state, msg) {
    const next = {
      messages: state && Array.isArray(state.messages) ? state.messages.slice() : [],
      seq: state && state.seq ? state.seq : 0,
      mode: state && state.mode ? state.mode : "agent",
    };
    if (!msg) return next;
    if (msg.type === "chat-mode" && (msg.mode === "chat" || msg.mode === "agent")) {
      next.mode = msg.mode;
      return next;
    }
    if (msg.type === "chat-snapshot") {
      next.messages = Array.isArray(msg.messages) ? msg.messages.slice() : [];
      next.seq = Number(msg.seq) || 0;
      if (msg.mode === "chat" || msg.mode === "agent") next.mode = msg.mode;
      return next;
    }
    if (msg.type !== "chat") return next;
    const line = msg.message || msg;
    const seq = Number(line.seq || msg.seq) || 0;
    if (seq && next.seq && seq <= next.seq) return next;
    if (line && (line.body || line.text)) {
      next.messages.push({
        id: line.id || "",
        seq,
        author: line.author || "guest",
        role: line.role || "",
        body: line.body || line.text || "",
        createdAt: line.createdAt || "",
      });
    }
    if (seq) next.seq = seq;
    return next;
  }

  // renderChatLine returns escaped HTML for one chat message. Untrusted
  // author, role, and body cannot inject markup.
  function renderChatLine(msg, opts) {
    opts = opts || {};
    const author = escapeHtml(msg && msg.author ? msg.author : "guest");
    const role = escapeHtml(msg && msg.role ? msg.role : "");
    const body = escapeHtml(msg && msg.body ? msg.body : "");
    const when = escapeHtml(formatChatTime(msg && msg.createdAt));
    const send = opts.canSend && msg && msg.id
      ? `<button type="button" class="chatsend" data-id="${escapeHtml(msg.id)}">Send to Agent</button>`
      : "";
    return `<div class="chatline" data-seq="${Number(msg && msg.seq) || 0}"><div class="chatmeta"><b>${author}</b>${role ? " · " + role : ""}${when ? " · " + when : ""}${send}</div><div class="chatbody">${body}</div></div>`;
  }

  function formatChatTime(v) {
    if (!v) return "";
    const d = new Date(v);
    if (Number.isNaN(d.getTime())) return "";
    return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  }

  function mdEscape(s) {
    return String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
  }
  function mdInline(s) {
    return mdEscape(s).replace(/`([^`]+)`/g, "<code>$1</code>").replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>");
  }
  // mdToHtml is the reader-mode renderer: escape first, then a small
  // subset of markdown. Untrusted terminal text cannot inject HTML.
  function mdToHtml(text) {
    let html = "", inCode = false, inList = false;
    const close = () => { if (inList) { html += "</ul>"; inList = false; } };
    for (const raw of String(text || "").split("\n")) {
      const line = raw.replace(/\s+$/, "");
      if (line.trim().startsWith("```")) {
        if (inCode) { html += "</code></pre>"; inCode = false; } else { close(); html += "<pre><code>"; inCode = true; }
        continue;
      }
      if (inCode) { html += mdEscape(raw) + "\n"; continue; }
      const h = line.match(/^(#{1,3})\s+(.*)/), li = line.match(/^\s*[-*]\s+(.*)/);
      if (h) { close(); html += `<h${h[1].length}>${mdInline(h[2])}</h${h[1].length}>`; }
      else if (li) { if (!inList) { html += "<ul>"; inList = true; } html += `<li>${mdInline(li[1])}</li>`; }
      else if (line.trim() === "") { close(); }
      else { close(); html += `<p>${mdInline(line)}</p>`; }
    }
    if (inCode) html += "</code></pre>";
    close();
    return html;
  }

  // applySessionOutput reconstructs a host-session terminal byte stream
  // from replay/pty events. Replay resets; pty frames with a stale or
  // duplicate seq are ignored so reconnect catch-up cannot double-write.
  function applySessionOutput(state, msg) {
    const next = { bytes: state && state.bytes ? state.bytes : "", seq: state && state.seq ? state.seq : 0 };
    if (!msg || (msg.type !== "replay" && msg.type !== "pty")) return next;
    const chunk = msg.plain != null ? String(msg.plain) : "";
    const seq = Number(msg.seq) || 0;
    if (msg.type === "replay") {
      next.bytes = chunk;
      next.seq = seq;
      return next;
    }
    if (seq && next.seq && seq <= next.seq) return next;
    next.bytes += chunk;
    if (seq) next.seq = seq;
    return next;
  }

  const lib = { FRAME_PTY, FRAME_CTRL, FRAME_REPLAY, b64urlDecode, importKey, sealFrame, openFrame, rebase, diffOp, sessionCaps, mdToHtml, applySessionOutput, escapeHtml, applyChatEvent, renderChatLine, chatByteLength };
  root.TandemLib = lib;
  if (typeof module !== "undefined" && module.exports) module.exports = lib;
})(typeof globalThis !== "undefined" ? globalThis : this);
