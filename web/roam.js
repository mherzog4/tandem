(function () {
  "use strict";

  const TOKEN_KEY = "tandem_host_token";
  let token = localStorage.getItem(TOKEN_KEY) || "";
  let state = { places: [], sessions: [], terminals: [], plugins: [], me: {} };
  let current = null;
  let watchWS = null;
  let presence = { places: {}, sessions: {}, terminals: {} };

  const $ = (id) => document.getElementById(id);

  function fragToken() {
    const frag = new URLSearchParams(location.hash.slice(1));
    return frag.get("t") || "";
  }

  function inviteFromPath() {
    const m = location.pathname.match(/^\/invite\/([^/]+)/);
    return m && m[1];
  }

  async function api(path, opts) {
    opts = opts || {};
    const headers = Object.assign({ "Content-Type": "application/json" }, opts.headers || {});
    if (token) headers.Authorization = "Bearer " + token;
    const res = await fetch(path, Object.assign({}, opts, { headers }));
    const text = await res.text();
    let data = null;
    try { data = text ? JSON.parse(text) : null; } catch { data = { error: text }; }
    if (!res.ok) throw new Error((data && data.error) || res.statusText);
    return data;
  }

  function show(id) {
    $("login").classList.toggle("on", id === "login");
    $("invite").classList.toggle("on", id === "invite");
    $("shell").classList.toggle("on", id === "shell");
  }

  async function boot() {
    const inv = inviteFromPath();
    if (inv) {
      show("invite");
      $("invitebtn").onclick = async () => {
        try {
          const out = await api("/api/auth/redeem", { method: "POST", body: JSON.stringify({ invite: inv, name: $("invitename").value.trim() || "guest" }) });
          token = out.token;
          localStorage.setItem(TOKEN_KEY, token);
          history.replaceState({}, "", "/");
          await enter();
        } catch (e) { $("inviteerr").textContent = e.message; }
      };
      return;
    }
    const ft = fragToken();
    if (ft) {
      token = ft;
      localStorage.setItem(TOKEN_KEY, token);
      history.replaceState({}, "", "/");
    }
    if (!token) { show("login"); return; }
    try { await enter(); } catch { show("login"); }
  }

  $("loginbtn").onclick = async () => {
    token = $("token").value.trim();
    try {
      await api("/api/auth/owner", { method: "POST", body: JSON.stringify({ token }) });
      localStorage.setItem(TOKEN_KEY, token);
      await enter();
    } catch (e) {
      // Non-owner tokens skip the owner cookie and just try /api/me.
      try {
        localStorage.setItem(TOKEN_KEY, token);
        await enter();
      } catch (e2) { $("loginerr").textContent = e2.message; }
    }
  };

  async function enter() {
    state = await api("/api/state");
    show("shell");
    $("who").textContent = (state.me && state.me.name) || "";
    renderTree();
    renderPlugins();
    const roots = visibleRoots();
    if (roots[0]) openPlace(roots[0].id);
    watch();
  }

  function watch() {
    const proto = location.protocol === "https:" ? "wss" : "ws";
    const ws = new WebSocket(proto + "://" + location.host + "/ws?token=" + encodeURIComponent(token));
    watchWS = ws;
    ws.onopen = () => { if (current) sendHere(current); };
    ws.onmessage = (ev) => {
      try {
        const msg = JSON.parse(ev.data);
        if (msg.type === "state") {
          state = msg.state;
          renderTree();
          renderPlugins();
          if (current) openPlace(current, true);
        }
        if (msg.type === "presence-snapshot") {
          presence = { places: msg.places || {}, sessions: msg.sessions || {}, terminals: msg.terminals || {} };
          renderTree();
          renderPresence();
        }
      } catch {}
    };
    ws.onclose = () => { watchWS = null; setTimeout(watch, 1500); };
  }

  function sendHere(placeId) {
    if (watchWS && watchWS.readyState === 1 && placeId) {
      watchWS.send(JSON.stringify({ type: "here", placeId }));
    }
  }

  function membersAt(placeId) {
    return (presence.places && presence.places[placeId]) || [];
  }

  function renderPresence() {
    const el = $("presence");
    if (!el) return;
    el.innerHTML = "";
    const members = current ? membersAt(current) : [];
    if (!members.length) {
      const empty = document.createElement("p");
      empty.className = "muted";
      empty.textContent = "Nobody else is here right now.";
      el.appendChild(empty);
      return;
    }
    members.forEach((m) => {
      const row = document.createElement("div");
      row.className = "card";
      const name = document.createElement("b");
      name.textContent = m.name || "guest";
      row.appendChild(name);
      const meta = document.createElement("div");
      meta.className = "muted";
      const tabs = m.tabs > 1 ? " · " + m.tabs + " tabs" : "";
      meta.textContent = (m.role || "") + " · " + (m.status || "watching") + tabs + (m.kind === "guest" ? " · guest link" : "");
      row.appendChild(meta);
      el.appendChild(row);
    });
  }

  function childrenOf(id) {
    return (state.places || []).filter((p) => p.parentId === id);
  }

  function visibleRoots() {
    const ids = new Set((state.places || []).map((p) => p.id));
    return (state.places || []).filter((p) => !p.parentId || !ids.has(p.parentId));
  }

  function renderTree() {
    const el = $("tree");
    el.innerHTML = "";
    const walk = (place, depth) => {
      const d = document.createElement("div");
      d.className = "place" + (current === place.id ? " active" : "");
      d.style.paddingLeft = 6 + depth * 12 + "px";
      d.textContent = place.name;
      const k = document.createElement("small");
      const n = membersAt(place.id).length;
      k.textContent = place.kind + (n ? " · " + n : "");
      d.appendChild(k);
      d.onclick = () => openPlace(place.id);
      el.appendChild(d);
      childrenOf(place.id).forEach((c) => walk(c, depth + 1));
    };
    visibleRoots().forEach((root) => walk(root, 0));
  }

  async function openPlace(id, quiet) {
    current = id;
    sendHere(id);
    renderTree();
    const detail = await api("/api/places/" + id);
    if (detail.presence) {
      presence.places = presence.places || {};
      presence.places[id] = detail.presence;
    }
    $("title").textContent = detail.place.name;
    $("blurb").textContent = (detail.path || []).map((p) => p.name).join(" / ") + " · role " + detail.role;
    const view = $("placeview");
    view.innerHTML = "";

    const actions = document.createElement("div");
    actions.className = "row";
    if (detail.place.kind !== "session") {
      const b1 = document.createElement("button");
      b1.className = "ghost";
      b1.textContent = "New workspace";
      b1.onclick = () => createPlace(id, "workspace");
      const b2 = document.createElement("button");
      b2.textContent = "Start session";
      b2.onclick = () => startSession(id);
      actions.append(b1, b2);
    }
    view.appendChild(actions);
    renderPresence();

    renderMachine(detail);
    renderTerminals(id, detail);

    const sess = (state.sessions || []).find((s) => s.placeId === id);
    if (sess) {
      const card = document.createElement("div");
      card.className = "card";
      card.textContent = "Session · " + sess.status + (sess.command ? " · " + sess.command.join(" ") : "");
      const open = document.createElement("button");
      open.textContent = "Open live session";
      open.onclick = () => { location.href = "/session/" + sess.id; };
      card.appendChild(document.createElement("br"));
      card.appendChild(open);
      if (sess.joinUrl) {
        const link = document.createElement("div");
        link.className = "muted";
        link.style.marginTop = "8px";
        link.textContent = "Guest link: " + sess.joinUrl;
        card.appendChild(link);
      }
      view.appendChild(card);
    }

    const things = document.createElement("div");
    things.innerHTML = "<h3>Things in effect</h3>";
    (detail.things || []).forEach((th) => {
      const c = document.createElement("div");
      c.className = "card";
      const title = document.createElement("b");
      title.textContent = th.kind;
      c.appendChild(title);
      c.appendChild(document.createTextNode(" " + th.name + (th.inherited ? " inherited from " + th.fromName : "")));
      const pre = document.createElement("pre");
      pre.textContent = th.content || "";
      pre.style.whiteSpace = "pre-wrap";
      c.appendChild(pre);
      things.appendChild(c);
    });
    const form = document.createElement("div");
    form.className = "row";
    form.innerHTML = "<select id='tkind'><option>instructions</option><option>document</option><option>domain</option><option>agent</option><option>env</option><option>defaults</option></select>";
    const name = document.createElement("input");
    name.placeholder = "name";
    name.id = "tname";
    const content = document.createElement("input");
    content.placeholder = "content";
    content.id = "tcontent";
    content.size = 32;
    const save = document.createElement("button");
    save.textContent = "Save thing";
    save.onclick = async () => {
      await api("/api/things", { method: "POST", body: JSON.stringify({
        placeId: id, kind: $("tkind").value, name: $("tname").value, content: $("tcontent").value,
      })});
      openPlace(id);
    };
    form.append(name, content, save);
    things.appendChild(form);
    view.appendChild(things);

    renderShare(detail);
    renderDomainBoard(id, detail.role);
    if (!quiet) loadPluginPanel();
  }

  async function createPlace(parentId, kind) {
    const name = prompt("Name");
    if (!name) return;
    await api("/api/places", { method: "POST", body: JSON.stringify({ parentId, kind, name }) });
    state = await api("/api/state");
    renderTree();
  }

  async function startSession(parentId) {
    const name = prompt("Session name", "pair") || "pair";
    const cmd = prompt("Command", "sh") || "sh";
    const sess = await api("/api/sessions", { method: "POST", body: JSON.stringify({
      parentId, name, command: cmd.split(/\s+/),
    })});
    location.href = "/session/" + sess.id;
  }

  $("newws").onclick = () => {
    const root = (state.places || []).find((p) => p.kind === "global");
    if (root) createPlace(root.id, "workspace");
  };

  async function renderShare(detail) {
    const el = $("share");
    el.innerHTML = "";
    const invBtn = document.createElement("button");
    invBtn.textContent = "Create invite";
    invBtn.onclick = async () => {
      const role = prompt("Role: viewer, participant, editor, admin", "participant") || "participant";
      const inv = await api("/api/invites", { method: "POST", body: JSON.stringify({ placeId: detail.place.id, role }) });
      alert(inv.url);
    };
    el.appendChild(invBtn);
    const roleLine = document.createElement("p");
    roleLine.className = "muted";
    roleLine.textContent = "Your role here: " + detail.role + (detail.place.private ? " · private" : " · inherits from parents");
    el.appendChild(roleLine);
    try {
      const grants = await api("/api/grants");
      const pathIds = (detail.path || []).map((p) => p.id);
      const table = document.createElement("table");
      table.innerHTML = "<tr><th>subject</th><th>role</th><th>from</th></tr>";
      grants.filter((g) => pathIds.indexOf(g.placeId) >= 0).forEach((g) => {
        const from = (detail.path || []).find((p) => p.id === g.placeId);
        const tr = document.createElement("tr");
        const inherited = g.placeId !== detail.place.id;
        [g.subject, g.role, inherited ? "inherited · " + (from ? from.name : "") : "this place"].forEach((text) => {
          const td = document.createElement("td");
          td.textContent = text;
          tr.appendChild(td);
        });
        table.appendChild(tr);
      });
      el.appendChild(table);
    } catch {}
  }

  function isAdmin() {
    return !!(state.me && (state.me.owner || state.me.admin));
  }

  function renderPlugins() {
    const el = $("plugins");
    el.innerHTML = "";
    (state.plugins || []).forEach((p) => {
      const d = document.createElement("div");
      d.className = "card";
      const title = document.createElement("div");
      title.textContent = (p.title || p.name) + (p.enabled ? "" : " (off)");
      d.appendChild(title);
      if (p.error) {
        const err = document.createElement("div");
        err.className = "err";
        err.textContent = p.error;
        d.appendChild(err);
      }
      if (isAdmin()) {
        const actions = document.createElement("div");
        actions.className = "plugactions";
        const toggle = document.createElement("button");
        toggle.className = "ghost";
        toggle.textContent = p.enabled ? "Disable" : "Enable";
        toggle.onclick = async () => {
          await api("/api/plugins/" + encodeURIComponent(p.name) + (p.enabled ? "/disable" : "/enable"), { method: "POST", body: "{}" });
          state = await api("/api/state");
          renderPlugins();
          if (current) loadPluginPanel();
        };
        const reload = document.createElement("button");
        reload.className = "ghost";
        reload.textContent = "Reload";
        reload.onclick = async () => {
          await api("/api/plugins/" + encodeURIComponent(p.name) + "/reload", { method: "POST", body: "{}" });
          state = await api("/api/state");
          renderPlugins();
          if (current) loadPluginPanel();
        };
        actions.append(toggle, reload);
        if (!p.builtin) {
          const rm = document.createElement("button");
          rm.className = "danger";
          rm.textContent = "Remove";
          rm.onclick = async () => {
            await api("/api/plugins/" + encodeURIComponent(p.name) + "/remove", { method: "POST", body: "{}" });
            state = await api("/api/state");
            renderPlugins();
          };
          actions.appendChild(rm);
        }
        d.appendChild(actions);
      }
      el.appendChild(d);
    });
    const install = $("plugininstall");
    if (install) install.classList.toggle("on", isAdmin());
    if (isAdmin()) {
      const reload = document.createElement("button");
      reload.className = "ghost";
      reload.textContent = "Reload plugins";
      reload.onclick = async () => {
        await api("/api/plugins/reload", { method: "POST", body: "{}" });
        state = await api("/api/state");
        renderPlugins();
        if (current) loadPluginPanel();
      };
      el.appendChild(reload);
    }
  }

  if ($("plugininstallbtn")) {
    $("plugininstallbtn").onclick = async () => {
      const raw = ($("pluginpath").value || "").trim();
      $("pluginerr").textContent = "";
      if (!raw) return;
      const body = raw.indexOf("://") >= 0 || raw.indexOf("git@") === 0 ? { url: raw } : { path: raw };
      try {
        await api("/api/plugins/install", { method: "POST", body: JSON.stringify(body) });
        $("pluginpath").value = "";
        state = await api("/api/state");
        renderPlugins();
      } catch (e) { $("pluginerr").textContent = e.message; }
    };
  }

  async function loadPluginPanel() {
    const panelEl = $("pluginpanel");
    panelEl.innerHTML = "";
    const place = current ? "?placeId=" + encodeURIComponent(current) : "";
    const enabled = (state.plugins || []).filter((p) => p.enabled);
    for (const p of enabled) {
      const panels = p.panels || [];
      for (const panel of panels) {
        if (p.name === "tandem.domain") continue;
        try {
          const out = await api("/api/plugins/" + encodeURIComponent(p.name) + "/panel/" + encodeURIComponent(panel.id) + place);
          const wrap = document.createElement("div");
          wrap.className = "card";
          const frame = document.createElement("iframe");
          frame.setAttribute("sandbox", "");
          frame.setAttribute("referrerpolicy", "no-referrer");
          frame.srcdoc = out.html || "";
          frame.style.width = "100%";
          frame.style.border = "0";
          frame.style.minHeight = "80px";
          wrap.appendChild(frame);
          panelEl.appendChild(wrap);
        } catch {}
      }
    }
  }

  async function renderDomainBoard(placeId, role) {
    const view = $("placeview");
    const box = document.createElement("div");
    box.id = "domainboard";
    const heading = document.createElement("h3");
    heading.textContent = "Domain Board";
    box.appendChild(heading);
    view.appendChild(box);
    let snap;
    try {
      snap = await api("/api/places/" + encodeURIComponent(placeId) + "/domain");
    } catch (e) {
      const err = document.createElement("p");
      err.className = "err";
      err.textContent = e.message;
      box.appendChild(err);
      return;
    }
    const canWrite = !!snap.canWrite || role === "admin" || role === "editor";
    (snap.cards || []).forEach((c) => {
      const card = document.createElement("div");
      card.className = "card";
      const line = document.createElement("div");
      line.textContent = c.type + ": " + c.text + (c.state === "proposed" ? " (proposed)" : "") + (c.codeName ? " (code: " + c.codeName + ")" : "");
      card.appendChild(line);
      if (canWrite) {
        const row = document.createElement("div");
        row.className = "row";
        if (c.state === "proposed") {
          const ok = document.createElement("button");
          ok.textContent = "Confirm";
          ok.onclick = () => mutateDomain(placeId, { op: "confirm", id: c.id });
          row.appendChild(ok);
        }
        const del = document.createElement("button");
        del.className = "ghost";
        del.textContent = "Delete";
        del.onclick = () => mutateDomain(placeId, { op: "delete", id: c.id });
        row.appendChild(del);
        card.appendChild(row);
      }
      box.appendChild(card);
    });
    if (!(snap.cards || []).length) {
      const empty = document.createElement("p");
      empty.className = "muted";
      empty.textContent = "No domain cards yet.";
      box.appendChild(empty);
    }
    if (canWrite) {
      const form = document.createElement("div");
      form.className = "row";
      const kind = document.createElement("select");
      ["event", "command", "actor", "term"].forEach((t) => {
        const o = document.createElement("option");
        o.value = t;
        o.textContent = t;
        kind.appendChild(o);
      });
      const text = document.createElement("input");
      text.placeholder = "card text";
      text.size = 28;
      const add = document.createElement("button");
      add.textContent = "Add card";
      add.onclick = () => mutateDomain(placeId, { op: "add", cardType: kind.value, text: text.value });
      form.append(kind, text, add);
      box.appendChild(form);
    }
    if (snap.markdown) {
      const pre = document.createElement("pre");
      pre.textContent = snap.markdown;
      pre.style.whiteSpace = "pre-wrap";
      box.appendChild(pre);
    }
  }

  async function mutateDomain(placeId, body) {
    await api("/api/places/" + encodeURIComponent(placeId) + "/domain", { method: "POST", body: JSON.stringify(body) });
    openPlace(placeId);
  }

  function renderMachine(detail) {
    const view = $("placeview");
    const box = document.createElement("div");
    box.className = "card";
    const heading = document.createElement("b");
    heading.textContent = "SSH machine";
    box.appendChild(heading);
    const info = document.createElement("div");
    info.className = "muted";
    const machine = detail.machine || {};
    const target = machine.target || {};
    if (machine.configured) {
      info.textContent = (target.user || "") + "@" + (target.host || "") + ":" + (target.port || 22) +
        (target.cwd ? " · " + target.cwd : "") +
        (machine.inherited ? " · inherited from " + (machine.fromName || "") : "");
    } else {
      info.textContent = "No SSH machine on this place. Terminals run locally.";
    }
    box.appendChild(info);
    const caps = detail.caps || TandemLib.sessionCaps(detail.role, detail.place && detail.place.policy);
    if (caps.machineConfig) {
      const form = document.createElement("div");
      form.className = "row";
      const host = document.createElement("input");
      host.placeholder = "host";
      host.value = target.host || "";
      const port = document.createElement("input");
      port.placeholder = "port";
      port.size = 5;
      port.value = target.port || 22;
      const user = document.createElement("input");
      user.placeholder = "user";
      user.value = target.user || "";
      const ident = document.createElement("input");
      ident.placeholder = "identity file (absolute)";
      ident.size = 24;
      ident.value = target.identityFile || "";
      const known = document.createElement("input");
      known.placeholder = "known_hosts (absolute)";
      known.size = 24;
      known.value = target.knownHosts || "";
      const cwd = document.createElement("input");
      cwd.placeholder = "cwd";
      cwd.value = target.cwd || "";
      const save = document.createElement("button");
      save.textContent = "Save machine";
      save.onclick = async () => {
        await api("/api/places/" + encodeURIComponent(detail.place.id) + "/machine", {
          method: "PUT",
          body: JSON.stringify({
            host: host.value.trim(),
            port: Number(port.value) || 22,
            user: user.value.trim(),
            identityFile: ident.value.trim(),
            knownHosts: known.value.trim(),
            cwd: cwd.value.trim(),
            useAgent: !ident.value.trim(),
          }),
        });
        openPlace(detail.place.id);
      };
      const clear = document.createElement("button");
      clear.className = "ghost";
      clear.textContent = "Remove machine";
      clear.onclick = async () => {
        await api("/api/places/" + encodeURIComponent(detail.place.id) + "/machine", { method: "DELETE" });
        openPlace(detail.place.id);
      };
      form.append(host, port, user, ident, known, cwd, save, clear);
      box.appendChild(form);
    }
    view.appendChild(box);
  }

  function renderTerminals(placeId, detail) {
    const view = $("placeview");
    const box = document.createElement("div");
    const heading = document.createElement("h3");
    heading.textContent = "Terminals";
    box.appendChild(heading);
    const caps = detail.caps || TandemLib.sessionCaps(detail.role, detail.place && detail.place.policy);
    const list = (state.terminals || []).filter((tm) => tm.placeId === placeId);
    if (!list.length) {
      const empty = document.createElement("p");
      empty.className = "muted";
      empty.textContent = "No persistent terminals on this place.";
      box.appendChild(empty);
    }
    list.forEach((tm) => {
      const card = document.createElement("div");
      card.className = "card";
      const line = document.createElement("div");
      const attached = ((presence.terminals && presence.terminals[tm.id]) || []).map((m) => m.name).filter(Boolean);
      line.textContent = (tm.name || "terminal") + " · " + (tm.kind || "") + " · " + (tm.status || "") +
        (attached.length ? " · " + attached.join(", ") : "");
      card.appendChild(line);
      const row = document.createElement("div");
      row.className = "row";
      if (tm.status === "running") {
        const open = document.createElement("button");
        open.textContent = "Attach";
        open.onclick = () => { location.href = "/terminal/" + tm.id; };
        row.appendChild(open);
      }
      if (caps.terminalStop && tm.status === "running") {
        const stop = document.createElement("button");
        stop.className = "danger";
        stop.textContent = "Close";
        stop.onclick = async () => {
          await api("/api/terminals/" + encodeURIComponent(tm.id) + "/stop", { method: "POST", body: "{}" });
          state = await api("/api/state");
          openPlace(placeId);
        };
        row.appendChild(stop);
      }
      card.appendChild(row);
      box.appendChild(card);
    });
    if (caps.terminalStart) {
      const start = document.createElement("button");
      start.textContent = "Start terminal";
      start.onclick = async () => {
        const name = prompt("Terminal name", "shell") || "shell";
        await api("/api/terminals", { method: "POST", body: JSON.stringify({ placeId, name, kind: "auto" }) });
        state = await api("/api/state");
        openPlace(placeId);
      };
      box.appendChild(start);
    }
    view.appendChild(box);
  }

  boot();
})();
