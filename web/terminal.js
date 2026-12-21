/* global Terminal, TandemLib */
(function () {
  "use strict";

  const token = localStorage.getItem("tandem_host_token") || new URLSearchParams(location.hash.slice(1)).get("t") || "";
  const id = location.pathname.split("/").pop();
  const statusEl = document.getElementById("status");
  const roleEl = document.getElementById("role");
  const rosterEl = document.getElementById("roster");
  const stopBtn = document.getElementById("stop");
  const term = new Terminal({ convertEol: true, fontSize: 13, disableStdin: true, theme: { background: "#0d1117" } });
  term.open(document.getElementById("term"));

  let role = "viewer";
  let caps = TandemLib.sessionCaps(role, "stakeholder");
  let lastSeq = 0;
  let ws;

  function applyCaps() {
    caps = TandemLib.sessionCaps(role, "stakeholder");
    term.options.disableStdin = !caps.terminalInput;
    stopBtn.hidden = !caps.terminalStop;
  }

  function renderRoster(members) {
    const names = (members || []).map((m) => m.name || "guest");
    rosterEl.textContent = names.length ? "attached: " + names.join(", ") : "";
  }

  function decodeOutput(msg) {
    if (msg.plain != null) return String(msg.plain);
    const bin = atob(msg.data || "");
    const bytes = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
    return bytes;
  }

  function writeOutput(msg) {
    if (msg.type === "replay") {
      term.reset();
      term.write(decodeOutput(msg));
      lastSeq = Number(msg.seq) || 0;
      return;
    }
    if (msg.type !== "pty") return;
    const seq = Number(msg.seq) || 0;
    if (seq && lastSeq && seq <= lastSeq) return;
    term.write(decodeOutput(msg));
    if (seq) lastSeq = seq;
  }

  function syncSize(cols, rows) {
    cols = Number(cols) || 0;
    rows = Number(rows) || 0;
    if (cols > 0 && rows > 0 && (term.cols !== cols || term.rows !== rows)) {
      term.resize(cols, rows);
    }
    if (caps.terminalResize && ws && ws.readyState === 1) {
      ws.send(JSON.stringify({ type: "resize", cols: term.cols, rows: term.rows }));
    }
  }

  function connect() {
    const proto = location.protocol === "https:" ? "wss" : "ws";
    ws = new WebSocket(proto + "://" + location.host + "/ws/terminal/" + encodeURIComponent(id) + "?token=" + encodeURIComponent(token));
    ws.onopen = () => {
      statusEl.textContent = "attached";
    };
    ws.onmessage = (ev) => {
      let msg;
      try { msg = JSON.parse(ev.data); } catch { return; }
      if (msg.type === "hello") {
        role = msg.role || "viewer";
        if (msg.caps) caps = msg.caps;
        else applyCaps();
        applyCaps();
        roleEl.textContent = role;
        statusEl.textContent = msg.status || "attached";
        renderRoster(msg.presence);
        syncSize(msg.cols, msg.rows);
        return;
      }
      if (msg.type === "presence") {
        renderRoster(msg.roster);
        return;
      }
      if (msg.type === "exit") {
        statusEl.textContent = "exited";
        return;
      }
      writeOutput(msg);
    };
    ws.onclose = () => {
      statusEl.textContent = "detached";
      setTimeout(connect, 1500);
    };
  }

  term.onData((data) => {
    if (!caps.terminalInput || !ws || ws.readyState !== 1) return;
    ws.send(JSON.stringify({ type: "keys", keys: data }));
  });
  term.onResize((size) => {
    if (!caps.terminalResize || !ws || ws.readyState !== 1) return;
    ws.send(JSON.stringify({ type: "resize", cols: size.cols, rows: size.rows }));
  });

  document.getElementById("detach").onclick = () => { location.href = "/"; };
  stopBtn.onclick = async () => {
    await fetch("/api/terminals/" + encodeURIComponent(id) + "/stop", {
      method: "POST",
      headers: { Authorization: "Bearer " + token, "Content-Type": "application/json" },
      body: "{}",
    });
    location.href = "/";
  };

  applyCaps();
  connect();
})();
