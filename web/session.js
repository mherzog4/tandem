/* global Terminal, TandemLib */
(function () {
  "use strict";

  const token = localStorage.getItem("tandem_host_token") || new URLSearchParams(location.hash.slice(1)).get("t") || "";
  const id = location.pathname.split("/").pop();
  const statusEl = document.getElementById("status");
  const roleEl = document.getElementById("role");
  const input = document.getElementById("cinput");
  const runBtn = document.getElementById("run");
  const sendAgentBtn = document.getElementById("sendagent");
  const crunBtn = document.getElementById("crun");
  const keysBtn = document.getElementById("keys");
  const modeBadge = document.getElementById("modebadge");
  const modeToggle = document.getElementById("modetoggle");
  const chatLog = document.getElementById("chatlog");
  const chatForm = document.getElementById("chatform");
  const chatInput = document.getElementById("chatinput");
  const chatSendBtn = document.getElementById("chatsendbtn");
  const boardEl = document.getElementById("board");
  const readerEl = document.getElementById("reader");
  const readerMd = readerEl.querySelector(".md");
  const readerBtn = document.getElementById("readertoggle");
  const guardBar = document.getElementById("guardbar");
  const guardText = document.getElementById("guardtext");
  const guardApprove = document.getElementById("guardapprove");
  const guardReject = document.getElementById("guardreject");
  const controlBar = document.getElementById("controlbar");
  const controlText = document.getElementById("controltext");
  const controlChip = document.getElementById("controlchip");
  const reqBtn = document.getElementById("reqctl");
  const passBtn = document.getElementById("passctl");
  const takeBtn = document.getElementById("takectl");
  const requestsEl = document.getElementById("requests");

  const term = new Terminal({ convertEol: true, fontSize: 13, disableStdin: true, theme: { background: "#0d1117" } });
  term.open(document.getElementById("term"));

  let role = "viewer";
  let policy = "stakeholder";
  let caps = TandemLib.sessionCaps(role, policy);
  let last = "";
  let rev = 0;
  let ws;
  let name = "me";
  let chrome = { holder: "", author: "", tabs: [], requests: [], halt: null };
  let iHaveControl = false;
  let deskTab = "";
  let lastSeq = 0;
  let roster = [];
  let mode = "agent";
  let chatState = { messages: [], seq: 0, mode: "agent" };
  const rosterEl = document.getElementById("roster");

  const hex = (buf) => Array.from(new Uint8Array(buf), (b) => b.toString(16).padStart(2, "0")).join("");
  const canProve = !!(crypto.subtle && crypto.subtle.digest);
  const ctlSecret = hex(crypto.getRandomValues(new Uint8Array(32)));
  const ctlId = canProve
    ? crypto.subtle.digest("SHA-256", new TextEncoder().encode(ctlSecret)).then(hex)
    : Promise.resolve("");
  let myTab = "";
  ctlId.then((id) => { myTab = id; });
  let helloSent = false;

  function applyCaps() {
    caps = TandemLib.sessionCaps(role, policy);
    const chatBlocks = mode === "chat";
    runBtn.hidden = !caps.submit || (chatBlocks && !caps.chatSend);
    sendAgentBtn.hidden = !caps.chatSend;
    keysBtn.hidden = !caps.keys || (chatBlocks && !caps.chatSend);
    input.disabled = !caps.compose;
    modeBadge.textContent = mode === "chat" ? "chat" : "agent";
    modeBadge.classList.toggle("chat", mode === "chat");
    modeToggle.hidden = !caps.chatMode;
    modeToggle.textContent = mode === "chat" ? "agent mode" : "chat mode";
    chatInput.hidden = !caps.chatPost;
    chatSendBtn.hidden = !caps.chatPost;
    chatInput.disabled = !caps.chatPost;
    crunBtn.hidden = !iHaveControl || chatBlocks;
    readerBtn.hidden = !caps.reader;
    document.getElementById("voicebtn").hidden = !caps.call;
    document.getElementById("cambtn").hidden = !caps.call;
    document.getElementById("screenbtn").hidden = !caps.call;
    const pending = (chrome.requests || []).some((r) => r.tab === myTab);
    reqBtn.hidden = !caps.requestControl || iHaveControl;
    reqBtn.disabled = pending;
    reqBtn.textContent = pending ? "requested" : "request control";
    passBtn.hidden = !caps.passControl;
    takeBtn.hidden = !caps.passControl || !chrome.holder;
    guardApprove.hidden = !caps.guardOverride;
    guardReject.hidden = !caps.guardOverride;
    controlBar.hidden = !caps.read;
    term.options.disableStdin = chatBlocks ? !caps.chatSend : !(caps.keys || iHaveControl);
  }

  function renderChat() {
    chatLog.innerHTML = chatState.messages.map((m) => TandemLib.renderChatLine(m, { canSend: caps.chatSend })).join("");
    chatLog.querySelectorAll(".chatsend").forEach((btn) => {
      btn.onclick = () => send({ type: "chat-send", id: btn.dataset.id });
    });
    chatLog.scrollTop = chatLog.scrollHeight;
  }

  function applyChat(msg) {
    chatState = TandemLib.applyChatEvent(chatState, msg);
    mode = chatState.mode || mode;
    renderChat();
    applyCaps();
  }

  function renderChrome() {
    const holder = chrome.author || (chrome.holder ? "someone" : "");
    controlChip.textContent = holder ? "🎮 " + holder + " has control" : "host has control";
    controlText.textContent = holder ? holder + " is driving the terminal." : "Admin can pass control to a participant.";
    requestsEl.textContent = "";
    (chrome.requests || []).forEach((r) => {
      const span = document.createElement("span");
      span.textContent = " · " + r.author + " requests control ";
      requestsEl.appendChild(span);
      if (caps.passControl) {
        const grant = document.createElement("button");
        grant.textContent = "grant";
        grant.onclick = () => send({ type: "control-pass", id: r.tab });
        const deny = document.createElement("button");
        deny.textContent = "deny";
        deny.onclick = () => send({ type: "control-deny", id: r.id });
        requestsEl.append(grant, deny);
      }
    });
    if (chrome.halt) showHalt(chrome.halt);
    else hideHalt();
    applyCaps();
  }

  function showHalt(h) {
    guardBar.hidden = false;
    guardText.textContent = "⛔ guard halted " + (h.author || "a guest") + "'s submit (" + (h.reason || "blocked") + ").";
    statusEl.textContent = "halted: " + (h.reason || "");
  }
  function hideHalt() {
    guardBar.hidden = true;
    guardText.textContent = "";
    if (statusEl.textContent.startsWith("halted:")) statusEl.textContent = "live";
  }

  async function announce() {
    if (helloSent || !canProve) return;
    helloSent = true;
    myTab = await ctlId;
    send({ type: "hello", author: name, token: myTab });
  }

  function renderRoster(members) {
    roster = members || [];
    if (!rosterEl) return;
    rosterEl.textContent = "";
    roster.forEach((m) => {
      const chip = document.createElement("span");
      chip.className = "who";
      const tabs = m.tabs > 1 ? " · " + m.tabs + " tabs" : "";
      chip.textContent = (m.name || "guest") + " · " + (m.role || "") + tabs;
      chip.title = (m.status || "") + (m.kind === "guest" ? " · guest link" : "");
      rosterEl.appendChild(chip);
    });
  }

  async function loadSavedChat() {
    try {
      const headers = token ? { Authorization: "Bearer " + token } : {};
      const res = await fetch("/api/sessions/" + encodeURIComponent(id) + "/chat", { headers });
      if (!res.ok) return;
      const data = await res.json();
      applyChat({ type: "chat-snapshot", mode: data.mode, seq: data.seq, messages: data.messages || [] });
    } catch { /* history stays empty until the socket catches up */ }
  }

  function connect() {
    const proto = location.protocol === "https:" ? "wss" : "ws";
    lastSeq = 0;
    ws = new WebSocket(proto + "://" + location.host + "/ws/session/" + encodeURIComponent(id) + "?token=" + encodeURIComponent(token));
    ws.onopen = () => { statusEl.textContent = "live"; helloSent = false; };
    ws.onclose = () => {
      statusEl.textContent = "disconnected";
      loadSavedChat();
      setTimeout(connect, 1000);
    };
    ws.onmessage = (ev) => {
      let msg;
      try { msg = JSON.parse(ev.data); } catch { return; }
      if (msg.type === "hello") {
        role = msg.role || "viewer";
        policy = msg.policy || "stakeholder";
        name = msg.name || name;
        roleEl.textContent = role + (msg.policy ? " · " + msg.policy : "") + (msg.status ? " · " + msg.status : "");
        if (msg.status === "exited") statusEl.textContent = "exited";
        if (msg.joinUrl) document.getElementById("join").textContent = "guest link ready";
        if (msg.chrome) chrome = Object.assign(chrome, msg.chrome);
        if (msg.presence && msg.presence.session) renderRoster(msg.presence.session);
        if (msg.mode === "chat" || msg.mode === "agent") {
          mode = msg.mode;
          chatState.mode = msg.mode;
        }
        applyCaps();
        renderChrome();
        announce();
        if (!canProve) statusEl.textContent = "live · calls and control need HTTPS";
        return;
      }
      if (msg.type === "pong") return;
      if (msg.type === "chat-snapshot" || msg.type === "chat" || msg.type === "chat-mode") {
        applyChat(msg);
        return;
      }
      if (msg.type === "replay" || msg.type === "pty") {
        const seq = Number(msg.seq) || 0;
        if (msg.type === "pty" && seq && lastSeq && seq <= lastSeq) return;
        const raw = atob(msg.data || "");
        if (msg.type === "replay") term.reset();
        term.write(raw);
        if (seq) lastSeq = seq;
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
        onCtrl(msg.json);
        return;
      }
      if (msg.type === "board-state") renderBoard(msg.json || []);
      if (msg.type === "exit") statusEl.textContent = "exited";
    };
  }

  async function onCtrl(c) {
    if (c.type === "composer-op" && c.op && c.op.rev) rev = c.op.rev;
    if (c.type === "composer-snapshot") {
      last = (c.snapshot && c.snapshot.text) || "";
      rev = (c.snapshot && c.snapshot.rev) || rev;
      if (document.activeElement !== input) input.value = last;
    }
    if (c.type === "board-state") renderBoard(c.cards || []);
    if (c.type === "chrome") {
      chrome = Object.assign(chrome, c);
      if (!c.halt) chrome.halt = null;
      renderChrome();
    }
    if (c.type === "control") {
      chrome.holder = c.id || "";
      chrome.author = c.author || "";
      iHaveControl = !!c.id && canProve && c.id === (await ctlId);
      deskTab = c.desktop || "";
      crunBtn.hidden = !iHaveControl || mode === "chat";
      document.getElementById("termwrap").classList.toggle("driving", iHaveControl);
      if (iHaveControl) term.focus();
      refreshDesk();
      renderChrome();
    }
    if (c.type === "halted") showHalt(c);
    if (c.type === "guard-cleared") {
      chrome.halt = null;
      hideHalt();
    }
    if (c.type === "rtc") {
      rtcChain = rtcChain.then(() => onRTC(c)).catch(() => {});
    }
    if (c.type === "submitted") statusEl.textContent = "ran";
    if (c.type === "presence") renderRoster(c.roster || []);
    if (c.type === "chat-snapshot" || c.type === "chat" || c.type === "chat-mode") applyChat(c);
  }

  function send(obj) {
    if (ws && ws.readyState === 1) ws.send(JSON.stringify(obj));
  }

  input.addEventListener("input", () => {
    if (!caps.compose) return;
    const next = input.value;
    const op = TandemLib.diffOp(last, next, name);
    op.baseRev = rev;
    last = next;
    send({ type: "op", op });
  });

  runBtn.onclick = () => send({ type: "submit" });
  sendAgentBtn.onclick = () => send({ type: "submit" });
  crunBtn.onclick = () => send({ type: "submit", token: ctlSecret, author: name });
  modeToggle.onclick = () => {
    if (!caps.chatMode) return;
    send({ type: "chat-mode", mode: mode === "chat" ? "agent" : "chat" });
  };
  chatForm.addEventListener("submit", (e) => {
    e.preventDefault();
    if (!caps.chatPost) return;
    const text = chatInput.value;
    if (!text.trim()) return;
    if (TandemLib.chatByteLength(text.trim()) > 4096) {
      statusEl.textContent = "chat message is too long";
      return;
    }
    send({ type: "chat", text });
    chatInput.value = "";
  });
  keysBtn.onclick = () => {
    const keys = prompt("Keys to send to the terminal (Admin only)");
    if (keys != null) send({ type: "keys", keys });
  };
  document.getElementById("boardtoggle").onclick = () => boardEl.classList.toggle("on");
  reqBtn.onclick = () => {
    send({ type: "control-request", token: ctlSecret, author: name });
    reqBtn.disabled = true;
    reqBtn.textContent = "requested";
  };
  passBtn.onclick = () => {
    const req = (chrome.requests || [])[0];
    if (req) send({ type: "control-pass", id: req.tab });
    else send({ type: "control-pass" });
  };
  takeBtn.onclick = () => send({ type: "control-revoke" });
  guardApprove.onclick = () => send({ type: "guard-approve", id: chrome.halt && chrome.halt.id });
  guardReject.onclick = () => send({ type: "guard-reject", id: chrome.halt && chrome.halt.id });

  term.onData((data) => {
    if (mode === "chat" && !caps.chatSend) return;
    if (caps.keys) send({ type: "keys", keys: data });
    else if (iHaveControl) send({ type: "keys", keys: data, token: ctlSecret, author: name });
  });

  // Reader mode: render xterm's resolved buffer as markdown.
  let readerOn = false, readerTimer = null;
  readerBtn.addEventListener("click", () => {
    if (!caps.reader) return;
    readerOn = !readerOn;
    readerEl.classList.toggle("on", readerOn);
    readerBtn.classList.toggle("active", readerOn);
    readerBtn.textContent = readerOn ? "🖥 terminal" : "📖 reader";
    if (readerOn) renderReader();
  });
  term.onRender(() => { if (readerOn && !readerTimer) readerTimer = setTimeout(() => { readerTimer = null; renderReader(); }, 300); });
  function renderReader() {
    const buf = term.buffer.active;
    const start = Math.max(0, buf.length - 1200);
    const lines = [];
    for (let i = start; i < buf.length; i++) lines.push(buf.getLine(i).translateToString(true));
    while (lines.length && lines[0].trim() === "") lines.shift();
    while (lines.length && lines[lines.length - 1].trim() === "") lines.pop();
    readerMd.innerHTML = TandemLib.mdToHtml(lines.join("\n"));
    readerEl.scrollTop = readerEl.scrollHeight;
  }

  // ---- Call: voice, webcam, screen share (WebRTC) -------------------
  const voiceBtn = document.getElementById("voicebtn");
  const muteBtn = document.getElementById("mutebtn");
  const camBtn = document.getElementById("cambtn");
  const screenBtn = document.getElementById("screenbtn");
  const stageEl = document.getElementById("stage");
  const ICE = { iceServers: [{ urls: "stun:stun.l.google.com:19302" }] };
  const peers = new Map();
  const local = { mic: null, cam: null, screen: null };
  const remoteKinds = new Map();
  let inCall = false;
  let rtcChain = Promise.resolve();
  const rtcSend = (to, signal) => send({ type: "rtc", author: name, token: ctlSecret, to, text: JSON.stringify(signal) });
  const localStreams = () => Object.values(local).filter(Boolean);
  const kindOf = (s) => (s === local.screen ? "screen" : s === local.cam ? "camera" : "mic");

  function tile(key, label, stream, opts = {}) {
    let el = stageEl.querySelector(`[data-key="${CSS.escape(key)}"]`);
    if (!el) {
      el = document.createElement("div");
      el.className = "tile" + (opts.screen ? " screen" : "");
      el.dataset.key = key;
      const v = document.createElement("video");
      v.autoplay = true;
      v.playsInline = true;
      v.muted = true;
      const cap = document.createElement("small");
      el.append(v, cap);
      if (opts.from) el.dataset.from = opts.from;
      if (opts.screen && opts.from) wireDesk(el, v);
      stageEl.appendChild(el);
      refreshDesk();
    }
    el.querySelector("small").textContent = label;
    el.querySelector("video").srcObject = stream;
    stageEl.hidden = false;
  }
  const deskOn = (el) => iHaveControl && !!deskTab && el.dataset.from === deskTab && el.classList.contains("screen");
  function refreshDesk() {
    for (const el of stageEl.querySelectorAll(".tile")) {
      const on = deskOn(el);
      el.classList.toggle("desk", on);
      el.tabIndex = on ? 0 : -1;
    }
  }
  let deskChain = Promise.resolve(), deskMove = null;
  function sendDesk(ev) {
    const text = JSON.stringify(ev);
    deskChain = deskChain.then(() => send({ type: "desk", author: name, token: ctlSecret, text }));
  }
  function wireDesk(el, v) {
    const at = (e) => {
      const r = v.getBoundingClientRect();
      const vw = v.videoWidth || r.width, vh = v.videoHeight || r.height;
      const k = Math.min(r.width / vw, r.height / vh);
      const w = vw * k, h = vh * k;
      const clamp = (n) => Math.min(1, Math.max(0, n));
      return { x: clamp((e.clientX - r.left - (r.width - w) / 2) / w), y: clamp((e.clientY - r.top - (r.height - h) / 2) / h) };
    };
    el.addEventListener("pointermove", (e) => {
      if (!deskOn(el)) return;
      const first = !deskMove;
      deskMove = { t: "move", ...at(e) };
      if (first) requestAnimationFrame(() => { sendDesk(deskMove); deskMove = null; });
    });
    for (const [type, t] of [["pointerdown", "down"], ["pointerup", "up"]]) {
      el.addEventListener(type, (e) => {
        if (!deskOn(el) || e.button > 2) return;
        e.preventDefault();
        if (t === "down") { el.focus(); el.setPointerCapture(e.pointerId); }
        sendDesk({ t, button: e.button, ...at(e) });
      });
    }
    el.addEventListener("contextmenu", (e) => { if (deskOn(el)) e.preventDefault(); });
    el.addEventListener("wheel", (e) => {
      if (!deskOn(el)) return;
      e.preventDefault();
      sendDesk({ t: "wheel", dy: e.deltaMode === 1 ? e.deltaY * 40 : e.deltaY });
    }, { passive: false });
    for (const [type, down] of [["keydown", true], ["keyup", false]]) {
      el.addEventListener(type, (e) => {
        if (!deskOn(el)) return;
        e.preventDefault();
        e.stopPropagation();
        sendDesk({ t: "key", code: e.code, down, shift: e.shiftKey, ctrl: e.ctrlKey, alt: e.altKey, meta: e.metaKey });
      });
    }
  }
  function untile(key) {
    stageEl.querySelector(`[data-key="${CSS.escape(key)}"]`)?.remove();
    stageEl.hidden = !stageEl.children.length;
  }
  function dropPeer(id) {
    const pc = peers.get(id);
    if (!pc) return;
    peers.delete(id);
    for (const a of pc._audio) a.srcObject = null;
    for (const sid of pc._streams) untile(`${id}:${sid}`);
    pc.close();
  }
  async function peer(id, who) {
    let pc = peers.get(id);
    if (pc) return pc;
    pc = new RTCPeerConnection(ICE);
    Object.assign(pc, { _polite: (await ctlId) < id, _making: false, _ignore: false, _pending: [], _audio: [], _streams: new Set() });
    peers.set(id, pc);
    pc.onnegotiationneeded = async () => {
      try {
        pc._making = true;
        await pc.setLocalDescription();
        rtcSend(id, { sdp: pc.localDescription });
      } catch { /* superseded */ } finally { pc._making = false; }
    };
    pc.onicecandidate = (e) => { if (e.candidate) rtcSend(id, { ice: e.candidate }); };
    pc.ontrack = ({ track, streams }) => {
      const s = streams[0];
      if (track.kind === "audio") {
        const a = new Audio();
        a.srcObject = s;
        a.play().catch(() => {});
        pc._audio.push(a);
        statusEl.textContent = "in a call with " + who;
        return;
      }
      pc._streams.add(s.id);
      const screen = remoteKinds.get(s.id) === "screen";
      tile(`${id}:${s.id}`, screen ? who + "'s screen" : who, s, { screen, from: id });
      s.onremovetrack = () => { if (!s.getTracks().length) untile(`${id}:${s.id}`); };
    };
    pc.onconnectionstatechange = () => {
      if (pc.connectionState === "failed" || pc.connectionState === "closed") dropPeer(id);
    };
    for (const s of localStreams()) {
      if (s !== local.mic) rtcSend(id, { stream: s.id, kind: kindOf(s) });
      for (const t of s.getTracks()) pc.addTrack(t, s);
    }
    if (!localStreams().length) pc.addTransceiver("audio", { direction: "recvonly" });
    return pc;
  }
  async function onRTC(ctrl) {
    const me = await ctlId;
    if (!inCall || ctrl.from === me || (ctrl.to !== "*" && ctrl.to !== me)) return;
    let s;
    try { s = JSON.parse(ctrl.signal); } catch { return; }
    if (s.leave) return dropPeer(ctrl.from);
    if (s.stream) return remoteKinds.set(s.stream, s.kind === "screen" ? "screen" : "camera");
    if (s.gone) return untile(`${ctrl.from}:${s.gone}`);
    if (s.join) return peer(ctrl.from, ctrl.author);
    const pc = await peer(ctrl.from, ctrl.author);
    if (s.sdp) {
      const collision = s.sdp.type === "offer" && (pc._making || pc.signalingState !== "stable");
      pc._ignore = !pc._polite && collision;
      if (pc._ignore) return;
      await pc.setRemoteDescription(s.sdp);
      for (const c of pc._pending.splice(0)) await pc.addIceCandidate(c).catch(() => {});
      if (s.sdp.type === "offer") {
        await pc.setLocalDescription();
        rtcSend(ctrl.from, { sdp: pc.localDescription });
      }
    } else if (s.ice) {
      if (pc.remoteDescription) await pc.addIceCandidate(s.ice).catch(() => {});
      else pc._pending.push(s.ice);
    }
  }
  function publish(stream) {
    const kind = kindOf(stream);
    for (const [id, pc] of peers) {
      if (kind !== "mic") rtcSend(id, { stream: stream.id, kind });
      for (const t of stream.getTracks()) pc.addTrack(t, stream);
    }
  }
  function withdraw(key) {
    const stream = local[key];
    if (!stream) return;
    local[key] = null;
    for (const pc of peers.values()) {
      for (const snd of pc.getSenders()) if (snd.track && stream.getTracks().includes(snd.track)) pc.removeTrack(snd);
    }
    for (const t of stream.getTracks()) t.stop();
    if (key !== "mic") rtcSend("*", { gone: stream.id });
    untile(`me:${key}`);
  }
  function setCallUI() {
    voiceBtn.textContent = inCall ? "📞 leave call" : "📞 call";
    voiceBtn.classList.toggle("active", inCall);
    muteBtn.hidden = !local.mic;
    camBtn.classList.toggle("active", !!local.cam);
    screenBtn.classList.toggle("active", !!local.screen);
    screenBtn.textContent = local.screen ? "🖥 stop sharing" : "🖥 share";
  }
  async function joinCall() {
    if (inCall || !caps.call || !canProve) return;
    const ice = await fetch("/ice", { headers: token ? { Authorization: "Bearer " + token } : {} }).then((r) => r.json(), () => null).catch(() => null);
    if (Array.isArray(ice) && ice.length) ICE.iceServers = ice;
    try {
      local.mic = await navigator.mediaDevices.getUserMedia({ audio: { echoCancellation: true, noiseSuppression: true } });
    } catch {
      statusEl.textContent = "microphone blocked: listen-only";
    }
    inCall = true;
    muteBtn.textContent = "mute";
    setCallUI();
    rtcSend("*", { join: true });
  }
  function leaveCall() {
    rtcSend("*", { leave: true });
    for (const id of [...peers.keys()]) dropPeer(id);
    for (const k of Object.keys(local)) withdraw(k);
    remoteKinds.clear();
    inCall = false;
    setCallUI();
  }
  voiceBtn.addEventListener("click", () => (inCall ? leaveCall() : joinCall()));
  muteBtn.addEventListener("click", () => {
    const t = local.mic?.getAudioTracks()[0];
    if (!t) return;
    t.enabled = !t.enabled;
    muteBtn.textContent = t.enabled ? "mute" : "unmute";
  });
  camBtn.addEventListener("click", async () => {
    if (!caps.call) return;
    if (local.cam) { withdraw("cam"); return setCallUI(); }
    await joinCall();
    try {
      local.cam = await navigator.mediaDevices.getUserMedia({ video: { width: { ideal: 1280 }, height: { ideal: 720 } } });
    } catch {
      statusEl.textContent = "camera blocked";
      return;
    }
    tile("me:cam", "you", local.cam);
    publish(local.cam);
    setCallUI();
  });
  screenBtn.addEventListener("click", async () => {
    if (!caps.call) return;
    if (local.screen) { withdraw("screen"); return setCallUI(); }
    await joinCall();
    try {
      local.screen = await navigator.mediaDevices.getDisplayMedia({ video: { width: { ideal: 5120 }, height: { ideal: 2880 }, frameRate: { ideal: 30 } }, audio: false });
    } catch { return; }
    const vt = local.screen.getVideoTracks()[0];
    vt.contentHint = "detail";
    vt.addEventListener("ended", () => { withdraw("screen"); setCallUI(); });
    tile("me:screen", "you are sharing", local.screen, { screen: true });
    publish(local.screen);
    setCallUI();
  });
  window.addEventListener("beforeunload", () => { if (inCall) rtcSend("*", { leave: true }); });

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
    if (caps.compose) {
      const add = document.createElement("button");
      add.textContent = "add card";
      add.onclick = () => {
        const text = prompt("Card text");
        if (text) send({ type: "board-add", cardType: "term", text });
      };
      boardEl.appendChild(add);
    }
  }

  applyCaps();
  loadSavedChat();
  connect();
})();
