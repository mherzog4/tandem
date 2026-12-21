// Tandem guest client: read-only terminal view (issue #5).
//
// Frames from the host are AES-256-GCM sealed; the session key lives in
// the URL fragment and never reaches the relay. Plaintext frames carry a
// 1-byte envelope: 0x00 = raw PTY bytes, 0x01 = JSON control (resize).
//
// This client has no code path that writes to the PTY: it never sends
// binary frames. That is the core Tandem invariant (FR6/FR21); the
// Composer (issue #10+) adds CRDT ops, still never stdin.

/* global Terminal, TandemLib */
(function () {
  "use strict";

  // Pure helpers and frame crypto live in lib.js (loaded first) so they can
  // be unit-tested outside the browser. See web/lib.test.mjs.
  const { FRAME_PTY, FRAME_CTRL, FRAME_REPLAY, importKey, sealFrame, openFrame, rebase, diffOp } = TandemLib;

  function sessionInfo() {
    const m = location.pathname.match(/\/s\/([^/]+)/);
    const frag = new URLSearchParams(location.hash.slice(1));
    // hostToken is a capability: present only on the link the daemon
    // prints for the host. It gates confirm/alias actions.
    return { id: m && m[1], keyB64: frag.get("k"), hostToken: frag.get("h") };
  }

  // Minimal markdown renderer for reader mode: escapes HTML, then handles
  // fenced code, ###-headings, -/* bullets, `code`, and **bold**. Not a full
  // parser — just enough to make agent output readable for a nontechnical guest.
  function mdEscape(s) { return s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;"); }
  function mdInline(s) {
    return mdEscape(s).replace(/`([^`]+)`/g, "<code>$1</code>").replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>");
  }
  function mdToHtml(text) {
    let html = "", inCode = false, inList = false;
    const close = () => { if (inList) { html += "</ul>"; inList = false; } };
    for (const raw of text.split("\n")) {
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

  const joinEl = document.getElementById("join");
  const appEl = document.getElementById("app");
  const statusEl = document.getElementById("status");
  const whoEl = document.getElementById("who");
  const latEl = document.getElementById("lat");
  const errEl = document.getElementById("joinerr");

  document.getElementById("go").addEventListener("click", start);
  document.getElementById("consentok").addEventListener("click", () => {
    window.__recConsented = true;
    document.getElementById("consent").style.display = "none";
  });
  document.getElementById("name").addEventListener("keydown", (e) => {
    if (e.key === "Enter") start();
  });

  async function start() {
    const name = document.getElementById("name").value.trim() || "guest";
    const { id, keyB64, hostToken } = sessionInfo();
    if (!id || !keyB64) {
      errEl.textContent = "Bad link: missing session ID or key fragment.";
      return;
    }
    let key;
    try {
      key = await importKey(keyB64);
    } catch {
      errEl.textContent = "Bad link: session key is invalid.";
      return;
    }

    // Stable room links (Slack, calendar) can be opened before the
    // engineer starts the session: wait here instead of failing.
    for (;;) {
      const live = await fetch(`/live/${encodeURIComponent(id)}`).then((r) => r.ok, () => false);
      if (live) break;
      errEl.textContent = "The engineer hasn't started this session yet. This page joins as soon as they do…";
      await new Promise((r) => setTimeout(r, 5000));
    }
    errEl.textContent = "";

    joinEl.style.display = "none";
    appEl.style.display = "block";

    // First-join onboarding: explain the compose-only model once, then
    // remember the dismissal so returning guests skip it.
    const onboardEl = document.getElementById("onboard");
    if (!localStorage.getItem("tandem_onboarded")) onboardEl.style.display = "flex";
    document.getElementById("onboardok").addEventListener("click", () => {
      onboardEl.style.display = "none";
      localStorage.setItem("tandem_onboarded", "1");
    });

    // Turn-state chip. Derived entirely client-side from the authoritative
    // composer doc: empty = the guest's turn to compose, non-empty = the
    // engineer is reviewing it. The host's "submitted" ctrl flips it to
    // "ran" for a beat before recomputing.
    const turnEl = document.getElementById("turnchip");
    let ranTimer = null;
    function setTurn(state, text) {
      turnEl.className = "badge chip-" + state;
      turnEl.textContent = text || (state === "yours" ? "your turn" : state === "reviewing" ? "engineer reviewing" : "engineer ran it");
    }
    function refreshTurn() {
      if (ranTimer) return;
      if (iHaveControl) setTurn("control", "🎮 you have control");
      else if (ctlHolder) setTurn("control", `🎮 ${ctlHolder} has control`);
      else setTurn(comp.chars.length > 0 ? "reviewing" : "yours");
    }

    // ---- Control handoff --------------------------------------------
    // The engineer can pass control (submit the shared prompt) to one
    // tab. This tab announces only SHA-256(secret); the secret itself
    // leaves only inside a "submit", which the relay forwards to the host
    // alone. Names are claimed, so control binds to the tab, not the name.
    const hex = (buf) => Array.from(new Uint8Array(buf), (b) => b.toString(16).padStart(2, "0")).join("");
    const ctlSecret = hex(crypto.getRandomValues(new Uint8Array(32)));
    const ctlId = crypto.subtle.digest("SHA-256", new TextEncoder().encode(ctlSecret)).then(hex);
    let ctlHolder = "", iHaveControl = false, ctlAnnounced = false;
    let deskTab = ""; // host's tab id when the host runs --desktop-control
    let guestMode = "agent";
    const crun = document.getElementById("crun");
    function syncGuestControl() {
      crun.hidden = !iHaveControl || guestMode === "chat";
      term.options.disableStdin = !iHaveControl || guestMode === "chat";
    }
    async function onControl(ctrl) {
      if (!ctlAnnounced) {
        ctlAnnounced = true;
        // The host link's capability marks this tab as the host's own, so
        // its screen share is the desktop a controller may drive.
        sendCtrl({ type: "hello", author: name, token: await ctlId, text: hostToken || "" });
      }
      iHaveControl = !!ctrl.id && ctrl.id === (await ctlId);
      ctlHolder = iHaveControl ? "" : (ctrl.author || "");
      syncGuestControl();
      // Full remote control: the terminal takes this tab's keyboard and
      // mouse while it holds control (xterm turns clicks and scrolls into
      // the mouse reports the agent's TUI asked for).
      document.getElementById("termwrap").classList.toggle("driving", iHaveControl);
      if (iHaveControl) term.focus();
      deskTab = ctrl.desktop || "";
      refreshDesk();
      refreshTurn();
    }
    // ---- Call: voice, webcam, screen share (WebRTC) -------------------
    // Tuple-style call between browsers. Media is peer to peer and
    // DTLS-SRTP encrypted; only signaling (SDP/ICE) rides the sealed
    // channel, forwarded by the host broker, which stamps the sender's
    // verified tab ID and name. Tracks come and go mid-call (camera,
    // screen), so each pair uses "perfect negotiation": the tab with the
    // smaller ID is polite and yields on an offer collision.
    // ICE servers come from the relay (/ice), so operators can add TURN.
    const voiceBtn = document.getElementById("voicebtn");
    const muteBtn = document.getElementById("mutebtn");
    const camBtn = document.getElementById("cambtn");
    const screenBtn = document.getElementById("screenbtn");
    const stageEl = document.getElementById("stage");
    const ICE = { iceServers: [{ urls: "stun:stun.l.google.com:19302" }] };
    const peers = new Map(); // tab id -> RTCPeerConnection
    const local = { mic: null, cam: null, screen: null }; // MediaStreams
    const remoteKinds = new Map(); // stream id -> "camera" | "screen"
    let inCall = false;
    let rtcChain = Promise.resolve();
    const rtcSend = (to, signal) =>
      sendCtrl({ type: "rtc", author: name, token: ctlSecret, to, text: JSON.stringify(signal) });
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
        v.muted = true; // audio plays through separate elements
        const cap = document.createElement("small");
        el.append(v, cap);
        // Click a tile to view it full screen (a screen share at 5K); the
        // caption always does, since a driven desktop takes the clicks.
        const zoom = () => (document.fullscreenElement ? document.exitFullscreen() : el.requestFullscreen?.());
        el.addEventListener("click", () => { if (!deskOn(el)) zoom(); });
        cap.addEventListener("click", (e) => { e.stopPropagation(); zoom(); });
        if (opts.from) el.dataset.from = opts.from;
        if (opts.screen && opts.from) wireDesk(el, v);
        stageEl.appendChild(el);
        refreshDesk();
      }
      el.querySelector("small").textContent = label;
      el.querySelector("video").srcObject = stream;
      stageEl.hidden = false;
    }
    // ---- Desktop control -------------------------------------------
    // With --desktop-control, the guest holding control drives the host's
    // real mouse and keyboard through the host's screen-share tile.
    // Positions go as fractions of the shared picture; the host maps them
    // onto its display and runs each Enter past the prompt guard.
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
      deskChain = deskChain.then(() => sendCtrl({ type: "desk", author: name, token: ctlSecret, text }));
    }
    function wireDesk(el, v) {
      // object-fit: contain letterboxes the picture; map inside it only.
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
        if (first) requestAnimationFrame(() => { sendDesk(deskMove); deskMove = null; }); // one move per frame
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
        } catch { /* superseded by a newer negotiation */ } finally {
          pc._making = false;
        }
      };
      pc.onicecandidate = (e) => { if (e.candidate) rtcSend(id, { ice: e.candidate }); };
      pc.ontrack = ({ track, streams }) => {
        const s = streams[0];
        if (track.kind === "audio") {
          const a = new Audio();
          a.srcObject = s;
          a.play().catch(() => {});
          pc._audio.push(a);
          statusEl.textContent = `🔊 in a call with ${who}`;
          return;
        }
        pc._streams.add(s.id);
        const screen = remoteKinds.get(s.id) === "screen";
        tile(`${id}:${s.id}`, screen ? `🖥 ${who}'s screen` : `📷 ${who}`, s, { screen, from: id });
        s.onremovetrack = () => { if (!s.getTracks().length) untile(`${id}:${s.id}`); };
      };
      pc.onconnectionstatechange = () => {
        if (pc.connectionState === "failed" || pc.connectionState === "closed") dropPeer(id);
      };
      // Tell the new peer what our video streams are, then send them.
      for (const s of localStreams()) {
        if (s !== local.mic) rtcSend(id, { stream: s.id, kind: kindOf(s) });
        for (const t of s.getTracks()) tuneSender(pc.addTrack(t, s), s);
      }
      // Listen-only member: a receive-only m-line still starts the offer.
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
      if (s.join) return peer(ctrl.from, ctrl.author); // adding tracks starts the offer
      const pc = await peer(ctrl.from, ctrl.author);
      if (s.sdp) {
        const collision = s.sdp.type === "offer" && (pc._making || pc.signalingState !== "stable");
        pc._ignore = !pc._polite && collision;
        if (pc._ignore) return;
        await pc.setRemoteDescription(s.sdp); // polite side rolls back implicitly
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

    // Screen shares keep their resolution (sharp code at up to 5K) and
    // drop frame rate under congestion instead; cameras use defaults.
    function tuneSender(sender, stream) {
      if (stream !== local.screen) return;
      const p = sender.getParameters();
      p.degradationPreference = "maintain-resolution";
      if (!p.encodings || !p.encodings.length) p.encodings = [{}];
      p.encodings[0].maxBitrate = 8_000_000;
      sender.setParameters(p).catch(() => { /* not negotiated yet; browser defaults apply */ });
    }

    // Publish a local stream to every peer (renegotiates), or withdraw it.
    function publish(stream) {
      const kind = kindOf(stream);
      for (const [id, pc] of peers) {
        if (kind !== "mic") rtcSend(id, { stream: stream.id, kind });
        for (const t of stream.getTracks()) tuneSender(pc.addTrack(t, stream), stream);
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
      screenBtn.textContent = local.screen ? "🖥 stop sharing" : "🖥 share screen";
    }
    async function joinCall() {
      if (inCall) return;
      // The relay operator may add TURN servers (TANDEM_ICE_SERVERS).
      const ice = await fetch("/ice").then((r) => r.json(), () => null).catch(() => null);
      if (Array.isArray(ice) && ice.length) ICE.iceServers = ice;
      try {
        local.mic = await navigator.mediaDevices.getUserMedia({ audio: { echoCancellation: true, noiseSuppression: true } });
      } catch {
        statusEl.textContent = "microphone blocked: you are in the call to listen and watch";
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
      muteBtn.textContent = t.enabled ? "mute" : "🔇 unmute";
    });
    camBtn.addEventListener("click", async () => {
      if (local.cam) { withdraw("cam"); return setCallUI(); }
      await joinCall();
      try {
        local.cam = await navigator.mediaDevices.getUserMedia({ video: { width: { ideal: 1280 }, height: { ideal: 720 } } });
      } catch {
        statusEl.textContent = "camera blocked: allow it in the browser to turn it on";
        return;
      }
      tile("me:cam", "📷 you", local.cam);
      publish(local.cam);
      setCallUI();
    });
    screenBtn.addEventListener("click", async () => {
      if (local.screen) { withdraw("screen"); return setCallUI(); }
      await joinCall();
      try {
        // Up to 5K, like Tuple; "detail" tells the encoder to keep text sharp.
        local.screen = await navigator.mediaDevices.getDisplayMedia({
          video: { width: { ideal: 5120 }, height: { ideal: 2880 }, frameRate: { ideal: 30 } },
          audio: false,
        });
      } catch {
        return; // the person cancelled the picker
      }
      const vt = local.screen.getVideoTracks()[0];
      vt.contentHint = "detail";
      vt.addEventListener("ended", () => { withdraw("screen"); setCallUI(); }); // browser's own "Stop sharing"
      tile("me:screen", "🖥 you are sharing", local.screen, { screen: true });
      publish(local.screen);
      setCallUI();
    });
    window.addEventListener("beforeunload", () => { if (inCall) rtcSend("*", { leave: true }); });

    // Remote keys: batched per tick and sent in order (sealing is async,
    // so a promise chain keeps keystrokes from overtaking each other).
    let keyBuf = "", keyTimer = null, keyChain = Promise.resolve();
    function sendKeys(d) {
      if (!iHaveControl || guestMode === "chat") return;
      keyBuf += d;
      if (keyTimer) return;
      keyTimer = setTimeout(() => {
        const all = keyBuf;
        keyBuf = "";
        keyTimer = null;
        for (let i = 0; i < all.length; i += 1000) { // host caps a burst at 4 KiB
          const text = all.slice(i, i + 1000);
          keyChain = keyChain.then(() => sendCtrl({ type: "keys", author: name, token: ctlSecret, text }));
        }
      }, 8);
    }

    function runPrompt() {
      // Wait for our own edits to be acked so the host submits exactly
      // what this tab shows.
      if (!iHaveControl || guestMode === "chat" || comp.chars.length === 0 || inflight || sendQueue.length) return;
      sendCtrl({ type: "submit", author: name, token: ctlSecret });
    }
    function flashRan() {
      setTurn("ran");
      if (ranTimer) clearTimeout(ranTimer);
      ranTimer = setTimeout(() => { ranTimer = null; refreshTurn(); }, 3000);
    }

    const term = new Terminal({
      convertEol: false,
      scrollback: 10000,
      fontFamily: "ui-monospace, SFMono-Regular, Menlo, monospace",
      fontSize: 13,
      disableStdin: true, // read-only view; guest input arrives with the Composer
      theme: { background: "#0d1117" },
    });
    term.open(document.getElementById("term"));
    term.onData(sendKeys); // only while this tab holds control (disableStdin otherwise)
    term.onBinary(sendKeys); // legacy X10 mouse reports

    // Reader mode: render xterm's already-resolved screen buffer as clean,
    // larger markdown so a nontechnical guest reads prose, not raw ANSI.
    // Reads the buffer (not the PTY stream) so TUI repaints are already
    // settled. ponytail: last 1200 buffer lines, refreshed on render.
    const readerEl = document.getElementById("reader");
    const readerMd = readerEl.querySelector(".md");
    const readerBtn = document.getElementById("readertoggle");
    let readerOn = false, readerTimer = null;
    readerBtn.addEventListener("click", () => {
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
      readerMd.innerHTML = mdToHtml(lines.join("\n"));
      readerEl.scrollTop = readerEl.scrollHeight;
    }

    const proto = location.protocol === "https:" ? "wss" : "ws";
    const email = document.getElementById("email").value.trim();
    const qs = `name=${encodeURIComponent(name)}` + (email ? `&email=${encodeURIComponent(email)}` : "");
    const ws = new WebSocket(`${proto}://${location.host}/ws/join/${id}?${qs}`);
    ws.binaryType = "arraybuffer";

    // Allowlisted sessions (FR22) reject the upgrade with a 403; the
    // socket errors before opening. Reveal the email field and retry.
    const waitingEl = document.getElementById("waiting");
    let opened = false, waiting = false, admitted = false;
    ws.addEventListener("open", () => { opened = true; });
    ws.addEventListener("close", () => {
      if (waiting && !admitted) {
        // Declined or timed out in the waiting room.
        waitingEl.querySelector(".card").innerHTML =
          "🚪<br>The engineer didn't let you in<br><small>ask them to re-share the link if this was a mistake</small>";
        return;
      }
      if (opened) return;
      appEl.style.display = "none";
      joinEl.style.display = "flex";
      document.getElementById("email").hidden = false;
      errEl.textContent = "This session has a guest list — enter the email the host invited.";
    });

    // Decrypt strictly in arrival order: a queue, not concurrent awaits.
    let chain = Promise.resolve();

    ws.onmessage = (ev) => {
      if (typeof ev.data === "string") {
        try {
          const msg = JSON.parse(ev.data);
          if (msg.type === "presence") {
            statusEl.textContent = `${msg.name} ${msg.event === "join" ? "joined" : "left"}`;
            bumpRoster(msg.name, msg.event === "join" ? 1 : -1);
          } else if (msg.type === "roster" && Array.isArray(msg.names)) {
            setRoster(msg.names);
          } else if (msg.type === "waiting") {
            waiting = true;
            waitingEl.style.display = "flex";
            statusEl.textContent = "waiting to be admitted";
          }
        } catch { /* ignore malformed relay text */ }
        return;
      }
      chain = chain.then(async () => {
        let plain;
        try {
          plain = await openFrame(key, ev.data);
        } catch {
          return; // tampered/foreign frame: drop silently
        }
        if (waiting && !admitted) {
          // First host frame means we were admitted; drop the overlay.
          admitted = true;
          waiting = false;
          waitingEl.style.display = "none";
          statusEl.textContent = "live";
        }
        const kind = plain[0];
        const body = plain.slice(1);
        if (kind === FRAME_PTY) {
          term.write(body);
        } else if (kind === FRAME_REPLAY) {
          term.reset();
          term.write(body);
        } else if (kind === FRAME_CTRL) {
          try {
            const ctrl = JSON.parse(new TextDecoder().decode(body));
            if (ctrl.type === "resize" && ctrl.cols > 0 && ctrl.rows > 0) {
              term.resize(ctrl.cols, ctrl.rows);
            } else if (ctrl.type === "pong" && typeof ctrl.t === "number") {
              recordRTT(ctrl.t);
            } else if (ctrl.type === "recording") {
              // FR24: guests must acknowledge before continuing to view.
              if (ctrl.on && !window.__recConsented) {
                document.getElementById("consent").style.display = "flex";
              }
              statusEl.textContent = ctrl.on ? "🔴 recorded session" : "live";
            } else if (ctrl.type === "shutter") {
              statusEl.textContent = ctrl.on ? "⏸ host paused sharing" : "live";
              // Full overlay: guests must never sit on a frozen frame of
              // possibly sensitive content (FR4).
              document.getElementById("shutter").style.display = ctrl.on ? "flex" : "none";
            } else {
              handleComposerCtrl(ctrl);
            }
          } catch { /* ignore malformed control */ }
        }
      });
    };

    // Latency probe (FR3): sealed ping through the relay, echoed by the
    // host daemon. One-way ≈ RTT/2; avoids host/guest clock skew.
    const rtts = [];
    function recordRTT(sentAt) {
      rtts.push(performance.now() - sentAt);
      if (rtts.length > 60) rtts.shift();
      const sorted = [...rtts].sort((a, b) => a - b);
      const q = (p) => sorted[Math.min(sorted.length - 1, Math.floor(p * sorted.length))];
      latEl.textContent = `echo p50 ${(q(0.5) / 2).toFixed(0)}ms · p95 ${(q(0.95) / 2).toFixed(0)}ms`;
    }
    setInterval(async () => {
      if (ws.readyState !== WebSocket.OPEN) return;
      ws.send(await sealFrame(key, FRAME_CTRL, { type: "ping", t: performance.now() }));
    }, 5000);

    // ---- Prompt Composer (FR6/FR7) -------------------------------
    // Replica of the host-authoritative document. Char/author arrays
    // are code-point based to match the host's rune indexing.
    const comp = { rev: 0, chars: [], authors: [], cursors: {} };
    const cinput = document.getElementById("cinput");
    const cmirror = document.getElementById("cmirror");
    const cauthors = document.getElementById("cauthors");
    let shadow = ""; // optimistic local text (textarea contents)

    const hue = (a) => { let h = 0; for (const c of a) h = (h * 31 + c.codePointAt(0)) % 360; return h; };
    const colorOf = (a) => `hsl(${hue(a)} 70% 65%)`;

    // Presence roster: names of connected guests, kept live from the
    // relay's roster snapshot (on join) plus join/leave deltas. Counts
    // handle duplicate display names. The engineer is always shown since
    // a session without a host is already dead.
    const roster = new Map();
    const rosterEl = document.getElementById("roster");
    function renderRoster() {
      const chips = [["🧑‍💻 engineer", "#3fb950"]];
      for (const n of roster.keys()) chips.push([n, colorOf(n)]);
      rosterEl.innerHTML = chips
        .map(([label, color]) => `<span class="rchip"><span class="dot" style="background:${color}"></span>${esc(label)}</span>`)
        .join("");
    }
    function bumpRoster(n, delta) {
      const c = (roster.get(n) || 0) + delta;
      if (c <= 0) roster.delete(n); else roster.set(n, c);
      renderRoster();
    }
    function setRoster(names) {
      roster.clear();
      for (const n of names) roster.set(n, (roster.get(n) || 0) + 1);
      renderRoster();
    }
    renderRoster();

    async function sendCtrl(obj) {
      if (ws.readyState === WebSocket.OPEN) ws.send(await sealFrame(key, FRAME_CTRL, obj));
    }

    let guestChat = { messages: [], seq: 0, mode: "agent" };
    const guestChatEl = document.getElementById("guestchat");
    const guestChatLog = document.getElementById("guestchatlog");
    const guestChatForm = document.getElementById("guestchatform");
    const guestChatInput = document.getElementById("guestchatinput");
    const guestModeEl = document.getElementById("guestmode");
    function applyGuestChat(ctrl) {
      guestChat = TandemLib.applyChatEvent(guestChat, ctrl);
      guestMode = guestChat.mode || guestMode;
      if (guestChatEl) guestChatEl.classList.add("on");
      if (guestModeEl) {
        guestModeEl.style.display = "inline";
        guestModeEl.textContent = guestMode === "chat" ? "chat" : "agent";
      }
      if (guestChatLog) {
        guestChatLog.innerHTML = guestChat.messages.map((m) => TandemLib.renderChatLine(m)).join("");
        guestChatLog.scrollTop = guestChatLog.scrollHeight;
      }
      syncGuestControl();
    }
    if (guestChatForm) {
      guestChatForm.addEventListener("submit", (e) => {
        e.preventDefault();
        const text = (guestChatInput && guestChatInput.value) || "";
        if (!text.trim()) return;
        if (TandemLib.chatByteLength(text.trim()) > 4096) {
          statusEl.textContent = "chat message is too long";
          return;
        }
        sendCtrl({ type: "chat", author: name, text });
        guestChatInput.value = "";
      });
    }

    function applyOp(op) {
      const ins = Array.from(op.ins || "");
      comp.chars.splice(op.pos, op.del, ...ins);
      comp.authors.splice(op.pos, op.del, ...ins.map(() => op.author));
      comp.rev = op.rev;
      // Shift every remote caret the same way the text moved.
      for (const a in comp.cursors) {
        let p = comp.cursors[a];
        if (op.del > 0 && p > op.pos) p = Math.max(op.pos, p - op.del);
        if (ins.length && p >= op.pos) p += ins.length;
        comp.cursors[a] = p;
      }
    }

    // Apply a remote op into the local textarea without disturbing
    // unacked local edits: shift the remote position past our pending
    // inserts, splice, and move the caret if it sat after the change.
    function syncTextarea(op) {
      let rpos = op.pos;
      for (const p of [inflight, ...sendQueue]) {
        if (p && p.pos <= rpos) rpos += Array.from(p.ins || "").length - p.del;
      }
      rpos = Math.max(0, rpos);
      const chars = Array.from(shadow);
      rpos = Math.min(rpos, chars.length);
      const del = Math.min(op.del, chars.length - rpos);
      const ins = Array.from(op.ins || "");

      const caretUtf16 = cinput.selectionStart;
      let caret = Array.from(cinput.value.slice(0, caretUtf16)).length;
      chars.splice(rpos, del, ...ins);
      if (caret > rpos) caret = Math.max(rpos, caret - del) + ins.length;

      shadow = chars.join("");
      cinput.value = shadow;
      const utf16 = chars.slice(0, caret).join("").length;
      cinput.setSelectionRange(utf16, utf16);
      renderMirror();
    }

    // Escapes text AND attribute contexts: author names and buffer
    // content are guest-controlled (untrusted).
    function esc(s) {
      return String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/"/g, "&quot;").replace(/'/g, "&#39;");
    }

    function renderMirror() {
      let html = "";
      const carets = {};
      for (const [a, p] of Object.entries(comp.cursors)) {
        if (a !== name) (carets[p] = carets[p] || []).push(a);
      }
      for (let i = 0; i <= comp.chars.length; i++) {
        for (const a of carets[i] || []) {
          html += `<span class="caret" style="border-color:${colorOf(a)}" title="${esc(a)}"></span>`;
        }
        if (i < comp.chars.length) {
          html += `<span style="color:${colorOf(comp.authors[i])}">${esc(comp.chars[i])}</span>`;
        }
      }
      cmirror.innerHTML = html;
      const seen = [...new Set(comp.authors)];
      cauthors.innerHTML = seen.map((a) => `<span style="color:${colorOf(a)}">●</span> ${esc(a)}`).join("  ");
    }

    // Classic OT client (Jupiter model): at most one op in flight, the
    // rest queue locally. Own echoes advance the revision; remote ops
    // transform every pending op. Without this, rapid typing sends
    // stale baseRevs and the host transforms our ops against our OWN
    // earlier ops, interleaving text.
    let inflight = null;
    const sendQueue = [];

    function pump() {
      if (inflight || sendQueue.length === 0) return;
      inflight = sendQueue.shift();
      inflight.baseRev = comp.rev;
      sendCtrl({ type: "op", op: inflight });
    }

    // Shift a pending local op to account for a remote op that the
    // server ordered before it.
    cinput.addEventListener("input", () => {
      const now = cinput.value;
      const op = diffOp(shadow, now, name);
      shadow = now;
      if (op.del > 0 || op.ins) {
        sendQueue.push(op);
        pump();
      }
    });

    document.getElementById("cundo").addEventListener("click", () => sendCtrl({ type: "undo", author: name }));
    crun.addEventListener("click", runPrompt);
    cinput.addEventListener("keydown", (e) => {
      if (e.key === "Enter" && (e.ctrlKey || e.metaKey) && iHaveControl) {
        e.preventDefault();
        runPrompt();
      }
    });

    // ---- Dictation (FR9): push-to-talk via the browser's native
    // SpeechRecognition. No audio ever leaves through the relay and no
    // API keys are needed; the trade-off (speech is processed by the
    // browser vendor's recognizer) is documented in docs/compat.md. A
    // hosted Whisper backend can slot in behind insertDictation later.
    function insertDictation(text) {
      if (!text) return;
      cinput.focus();
      // execCommand fires the input event, so the normal op path runs.
      if (!document.execCommand("insertText", false, text)) {
        const s = cinput.selectionStart, e = cinput.selectionEnd;
        cinput.value = cinput.value.slice(0, s) + text + cinput.value.slice(e);
        cinput.setSelectionRange(s + text.length, s + text.length);
        cinput.dispatchEvent(new Event("input"));
      }
    }

    const micBtn = document.getElementById("cmic");
    const SR = window.SpeechRecognition || window.webkitSpeechRecognition;
    if (!SR) {
      micBtn.hidden = true; // Firefox: no native recognition
    } else {
      let rec = null;
      const start = (ev) => {
        ev.preventDefault();
        if (rec) return;
        rec = new SR();
        rec.continuous = true;
        rec.interimResults = true;
        rec.onresult = (e) => {
          let final = "";
          for (let i = e.resultIndex; i < e.results.length; i++) {
            if (e.results[i].isFinal) final += e.results[i][0].transcript;
            else statusEl.textContent = `🎤 ${e.results[i][0].transcript}`;
          }
          if (final) insertDictation(final.trim() + " ");
        };
        rec.onerror = (e) => { statusEl.textContent = `mic error: ${e.error}`; };
        rec.onend = () => { statusEl.textContent = "live"; };
        rec.start();
        micBtn.classList.add("rec");
        statusEl.textContent = "🎤 listening…";
      };
      const stop = () => {
        if (!rec) return;
        rec.stop();
        rec = null;
        micBtn.classList.remove("rec");
      };
      micBtn.addEventListener("mousedown", start);
      micBtn.addEventListener("touchstart", start);
      micBtn.addEventListener("mouseup", stop);
      micBtn.addEventListener("mouseleave", stop);
      micBtn.addEventListener("touchend", stop);
    }

    let cursorTimer = null;
    document.addEventListener("selectionchange", () => {
      if (document.activeElement !== cinput || cursorTimer) return;
      cursorTimer = setTimeout(() => {
        cursorTimer = null;
        const pos = Array.from(cinput.value.slice(0, cinput.selectionStart)).length;
        sendCtrl({ type: "cursor", author: name, pos });
      }, 200);
    });

    // ---- Pointing (FR10) and raise-hand (FR11) --------------------
    const pointerLayer = document.getElementById("pointer-layer");
    const termwrap = document.getElementById("termwrap");

    function showPing(author, fx, fy) {
      const el = document.createElement("div");
      el.className = "ping";
      el.style.borderColor = colorOf(author);
      el.style.left = `${fx * 100}%`;
      el.style.top = `${fy * 100}%`;
      const label = document.createElement("small");
      label.textContent = author;
      label.style.color = colorOf(author);
      el.appendChild(label);
      pointerLayer.appendChild(el);
      setTimeout(() => el.remove(), 2600);
    }

    // Alt-click (or double-click) the terminal to point at it.
    termwrap.addEventListener("click", (ev) => {
      if (!ev.altKey) return;
      const r = termwrap.getBoundingClientRect();
      const fx = (ev.clientX - r.left) / r.width;
      const fy = (ev.clientY - r.top) / r.height;
      showPing(name, fx, fy); // local echo
      sendCtrl({ type: "highlight", author: name, x: fx, y: fy });
    });

    const reactionsEl = document.getElementById("reactions");
    function showReaction(author, emoji) {
      const el = document.createElement("div");
      el.className = "react-item";
      el.textContent = `${emoji} ${author}`;
      reactionsEl.appendChild(el);
      setTimeout(() => el.remove(), 4100);
    }
    document.querySelectorAll("#reactbar button").forEach((btn) => {
      btn.addEventListener("click", () => {
        showReaction(name, btn.dataset.emoji); // local echo
        sendCtrl({ type: "react", author: name, emoji: btn.dataset.emoji });
      });
    });

    // Raise hand on text (FR11): select agent output, quote it into the
    // Composer as a correction the pair can edit and send. Uses the
    // normal op path — no new privileged message type.
    const quoteBtn = document.getElementById("quotebtn");
    term.onSelectionChange(() => {
      quoteBtn.hidden = term.getSelection().trim() === "";
    });
    quoteBtn.addEventListener("click", () => {
      const sel = term.getSelection().trim();
      if (!sel) return;
      const quoted = `> "${sel}" — `;
      cinput.focus();
      const end = cinput.value.length;
      cinput.setSelectionRange(end, end);
      if (!document.execCommand("insertText", false, (end ? "\n" : "") + quoted)) {
        cinput.value += (end ? "\n" : "") + quoted;
        cinput.dispatchEvent(new Event("input"));
      }
      quoteBtn.hidden = true;
    });
    // ---------------------------------------------------------------

    // ---- Domain Board (FR12 manual cards + FR16 ordering) ---------
    const boardEl = document.getElementById("board");
    document.getElementById("boardtoggle").addEventListener("click", () => {
      boardEl.hidden = !boardEl.hidden;
    });

    document.getElementById("cardform").addEventListener("submit", (ev) => {
      ev.preventDefault();
      const text = document.getElementById("cardtext").value.trim();
      if (!text) return;
      sendCtrl({
        type: "board-add",
        cardType: document.getElementById("cardtype").value,
        text,
        author: name,
      });
      document.getElementById("cardtext").value = "";
    });

    let dragId = null;

    function renderBoard(cards) {
      document.querySelectorAll(".lane").forEach((lane) => {
        const laneType = lane.dataset.type;
        const holder = lane.querySelector(".cards");
        holder.innerHTML = "";
        cards.filter((c) => c.type === laneType).forEach((c, idx) => {
          const el = document.createElement("div");
          el.className = `card ${c.state}`;
          el.dataset.type = c.type;
          el.dataset.id = c.id;
          el.dataset.index = idx;
          el.draggable = laneType === "event";

          const del = document.createElement("span");
          del.className = "del";
          del.textContent = "×";
          del.title = "remove card";
          del.addEventListener("click", () => sendCtrl({ type: "board-del", id: c.id, author: name }));

          const text = document.createElement("span");
          text.textContent = c.text;
          const meta = document.createElement("small");
          meta.textContent = `${c.author} · ${c.state}${c.codeName ? ` · code: ${c.codeName}` : ""}`;
          // Extractor provenance (FR12): hover shows the transcript
          // quote that produced the proposal.
          if (c.provenance) meta.title = `evidence: "${c.provenance}"`;

          el.append(del, text, meta);

          // Host-only controls (FR13): confirm proposed cards, map a
          // code-name alias (PRD risk 5). Gated by the capability token
          // server-side; guests simply don't render these.
          if (hostToken) {
            const row = document.createElement("small");
            if (c.state === "proposed") {
              const ok = document.createElement("button");
              ok.textContent = "✓ confirm";
              ok.className = "cardbtn";
              ok.addEventListener("click", () =>
                sendCtrl({ type: "board-confirm", id: c.id, author: name, token: hostToken }));
              row.appendChild(ok);
            }
            const alias = document.createElement("button");
            alias.textContent = c.codeName ? "edit code name" : "+ code name";
            alias.className = "cardbtn";
            alias.addEventListener("click", () => {
              const v = prompt(`Code name for "${c.text}"`, c.codeName || "");
              if (v !== null) sendCtrl({ type: "board-alias", id: c.id, text: v.trim(), author: name, token: hostToken });
            });
            row.appendChild(alias);
            el.appendChild(row);
          }

          // Double-click edits in place; stakeholder wording wins by
          // default so anyone can rewrite (FR13's editing half).
          el.addEventListener("dblclick", () => {
            const input = document.createElement("input");
            input.value = c.text;
            input.style.width = "95%";
            el.replaceChildren(input);
            input.focus();
            const commit = () => {
              const t = input.value.trim();
              if (t && t !== c.text) sendCtrl({ type: "board-edit", id: c.id, text: t, author: name });
              else renderBoard(comp.board || []);
            };
            input.addEventListener("blur", commit);
            input.addEventListener("keydown", (e) => { if (e.key === "Enter") input.blur(); });
          });

          // Drag ordering for events (FR16).
          if (el.draggable) {
            el.addEventListener("dragstart", () => { dragId = c.id; });
            el.addEventListener("dragover", (e) => { e.preventDefault(); el.classList.add("dragover"); });
            el.addEventListener("dragleave", () => el.classList.remove("dragover"));
            el.addEventListener("drop", (e) => {
              e.preventDefault();
              el.classList.remove("dragover");
              if (dragId && dragId !== c.id) {
                sendCtrl({ type: "board-move", id: dragId, toIndex: idx, author: name });
              }
              dragId = null;
            });
          }
          holder.appendChild(el);
        });
      });
    }
    // ---------------------------------------------------------------

    function handleComposerCtrl(ctrl) {
      if (ctrl.type === "composer-op" && ctrl.op) {
        applyOp(ctrl.op);
        if (ctrl.op.author === name && inflight) {
          // Our echo: revision advances, next queued op may fly.
          inflight = null;
          renderMirror();
          pump();
        } else {
          // Remote op: rebase everything we haven't been acked for.
          if (inflight) rebase(inflight, ctrl.op);
          sendQueue.forEach((p) => rebase(p, ctrl.op));
          syncTextarea(ctrl.op);
        }
        refreshTurn();
      } else if (ctrl.type === "composer-snapshot" && ctrl.snapshot) {
        comp.chars = Array.from(ctrl.snapshot.text || "");
        comp.authors = [];
        for (const sp of ctrl.snapshot.spans || []) {
          for (let i = 0; i < sp.len; i++) comp.authors.push(sp.author);
        }
        comp.rev = ctrl.snapshot.rev;
        shadow = comp.chars.join("");
        cinput.value = shadow;
        renderMirror();
        refreshTurn();
      } else if (ctrl.type === "recap" && typeof ctrl.markdown === "string") {
        // Session ended: show the recap over everything. Rendered as
        // plain text (no markdown lib) to keep the guest bundle
        // dependency-free and avoid any injection surface.
        const overlay = document.getElementById("recap");
        overlay.querySelector("pre").textContent = ctrl.markdown;
        overlay.style.display = "flex";
        statusEl.textContent = "session ended";
      } else if (ctrl.type === "rtc") {
        // One signal at a time: offers, answers and ICE must apply in order.
        rtcChain = rtcChain.then(() => onRTC(ctrl)).catch(() => {});
      } else if (ctrl.type === "halted") {
        statusEl.textContent = `⛔ the guard halted ${ctrl.author}'s submit (${ctrl.reason}). Only the engineer can run it now.`;
        setTurn("halted", "⛔ halted");
        if (ranTimer) clearTimeout(ranTimer);
        ranTimer = setTimeout(() => { ranTimer = null; refreshTurn(); }, 5000);
      } else if (ctrl.type === "control") {
        onControl(ctrl);
      } else if (ctrl.type === "submitted") {
        statusEl.textContent = "✓ the engineer ran it";
        flashRan();
      } else if (ctrl.type === "highlight" && ctrl.author !== name) {
        showPing(ctrl.author, ctrl.x, ctrl.y);
      } else if (ctrl.type === "react" && ctrl.author !== name) {
        showReaction(ctrl.author, ctrl.emoji);
      } else if (ctrl.type === "drift" && Array.isArray(ctrl.conflicts)) {
        // Vocabulary drift (FR17): surface without interrupting; each
        // flag can be dismissed or turned into a quoted correction.
        const bar = document.getElementById("driftbar");
        for (const cf of ctrl.conflicts.slice(0, 3)) {
          const el = document.createElement("div");
          el.className = "drift";
          const msg = document.createElement("div");
          const b = document.createElement("b");
          b.textContent = "⚠ vocabulary drift: ";
          msg.appendChild(b);
          msg.appendChild(document.createTextNode(`"${cf.usage}" conflicts with the confirmed card "${cf.cardText}"`));
          const actions = document.createElement("div");
          actions.className = "actions";
          const correct = document.createElement("button");
          correct.textContent = "✏ correct in composer";
          correct.addEventListener("click", () => {
            cinput.focus();
            const end = cinput.value.length;
            cinput.setSelectionRange(end, end);
            const text = `${end ? "\n" : ""}> "${cf.quote || cf.usage}" — this conflicts with "${cf.cardText}": `;
            if (!document.execCommand("insertText", false, text)) {
              cinput.value += text;
              cinput.dispatchEvent(new Event("input"));
            }
            el.remove();
          });
          const dismiss = document.createElement("button");
          dismiss.textContent = "dismiss";
          dismiss.addEventListener("click", () => el.remove());
          actions.append(correct, dismiss);
          el.append(msg, actions);
          bar.appendChild(el);
        }
      } else if (ctrl.type === "board-state") {
        comp.board = ctrl.cards || [];
        renderBoard(comp.board);
        if (boardEl.hidden && comp.board.length) boardEl.hidden = false;
      } else if (ctrl.type === "chat-snapshot" || ctrl.type === "chat" || ctrl.type === "chat-mode") {
        applyGuestChat(ctrl);
      } else if (ctrl.type === "cursor" && ctrl.author) {
        comp.cursors[ctrl.author] = ctrl.pos;
        renderMirror();
      }
    }
    // ---------------------------------------------------------------

    ws.onopen = () => { statusEl.textContent = "live"; whoEl.textContent = `you: ${name}`; };
    ws.onclose = (ev) => {
      statusEl.textContent = ev.reason === "session full" ? "session full (max 3)" : "disconnected";
    };
  }
})();
