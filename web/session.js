/* global Terminal, TandemLib */
(function () {
  "use strict";

  const token = localStorage.getItem("tandem_host_token") || new URLSearchParams(location.hash.slice(1)).get("t") || "";
  const id = location.pathname.split("/").pop();
  const statusEl = document.getElementById("status");
  const roleEl = document.getElementById("role");
  const input = document.getElementById("cinput");
  const runBtn = document.getElementById("run");
  const keysBtn = document.getElementById("keys");
  const boardEl = document.getElementById("board");

  const term = new Terminal({ convertEol: true, fontSize: 13, theme: { background: "#0d1117" } });
  term.open(document.getElementById("term"));

  let role = "viewer";
  let last = "";
  let rev = 0;
  let ws;

  function connect() {
    const proto = location.protocol === "https:" ? "wss" : "ws";
    ws = new WebSocket(proto + "://" + location.host + "/ws/session/" + encodeURIComponent(id) + "?token=" + encodeURIComponent(token));
    ws.onopen = () => { statusEl.textContent = "live"; };
    ws.onclose = () => { statusEl.textContent = "disconnected"; setTimeout(connect, 1000); };
    ws.onmessage = (ev) => {
      let msg;
      try { msg = JSON.parse(ev.data); } catch { return; }
      if (msg.type === "hello") {
        role = msg.role || "viewer";
        roleEl.textContent = role + (msg.policy ? " · " + msg.policy : "") + (msg.status ? " · " + msg.status : "");
        if (msg.status === "exited") statusEl.textContent = "exited";
        if (msg.joinUrl) document.getElementById("join").textContent = "guest link ready";
        const canRun = role === "admin" || (msg.policy === "open" && (role === "editor" || role === "admin"));
        runBtn.hidden = !canRun;
        keysBtn.hidden = role !== "admin";
        input.disabled = role === "viewer" || role === "none";
        return;
      }
      if (msg.type === "replay" || msg.type === "pty") {
        const raw = atob(msg.data || "");
        term.write(raw);
        return;
      }
      if (msg.type === "composer-snapshot") {
        const snap = msg.json || {};
        last = snap.text || "";
        rev = snap.rev || 0;
        if (document.activeElement !== input) input.value = last;
        return;
      }
      if (msg.type === "ctrl" && msg.json) {
        const c = msg.json;
        if (c.type === "composer-op" && c.op && c.op.rev) {
          rev = c.op.rev;
        }
        if (c.type === "composer-snapshot") {
          last = (c.snapshot && c.snapshot.text) || "";
          rev = (c.snapshot && c.snapshot.rev) || rev;
          if (document.activeElement !== input) input.value = last;
        }
        if (c.type === "board-state") renderBoard(c.cards || []);
        if (c.type === "halted") statusEl.textContent = "halted: " + (c.reason || "");
        return;
      }
      if (msg.type === "board-state") renderBoard(msg.json || []);
      if (msg.type === "exit") statusEl.textContent = "exited";
    };
  }

  function send(obj) {
    if (ws && ws.readyState === 1) ws.send(JSON.stringify(obj));
  }

  input.addEventListener("input", () => {
    const next = input.value;
    const op = TandemLib.diffOp(last, next, "me");
    op.baseRev = rev;
    last = next;
    send({ type: "op", op });
  });

  runBtn.onclick = () => send({ type: "submit" });
  keysBtn.onclick = () => {
    const keys = prompt("Keys to send to the terminal (Admin only)");
    if (keys != null) send({ type: "keys", keys });
  };
  document.getElementById("boardtoggle").onclick = () => boardEl.classList.toggle("on");

  term.onData((data) => {
    if (role === "admin") send({ type: "keys", keys: data });
  });

  function renderBoard(cards) {
    boardEl.innerHTML = "";
    (cards || []).forEach((c) => {
      const d = document.createElement("div");
      d.className = "card";
      d.textContent = c.type + ": " + c.text + (c.state === "proposed" ? " (proposed)" : "");
      if (c.state === "proposed" && role === "admin") {
        d.onclick = () => send({ type: "board-confirm", id: c.id });
      }
      boardEl.appendChild(d);
    });
    const add = document.createElement("button");
    add.textContent = "add card";
    add.onclick = () => {
      const text = prompt("Card text");
      if (text) send({ type: "board-add", cardType: "term", text });
    };
    boardEl.appendChild(add);
  }

  connect();
})();
