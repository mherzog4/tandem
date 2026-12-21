(function () {
  "use strict";

  const TOKEN_KEY = "tandem_host_token";
  let token = localStorage.getItem(TOKEN_KEY) || "";
  let state = { places: [], sessions: [], plugins: [], me: {} };
  let current = null;
  let watchWS = null;
  let presence = { places: {}, sessions: {} };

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
          presence = { places: msg.places || {}, sessions: msg.sessions || {} };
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

  function renderPlugins() {
    const el = $("plugins");
    el.innerHTML = "";
    (state.plugins || []).forEach((p) => {
      const d = document.createElement("div");
      d.className = "card";
      d.textContent = (p.title || p.name) + (p.enabled ? "" : " (off)");
      el.appendChild(d);
    });
    const reload = document.createElement("button");
    reload.className = "ghost";
    reload.textContent = "Reload plugins";
    reload.onclick = async () => {
      await api("/api/plugins/reload", { method: "POST", body: "{}" });
      state = await api("/api/state");
      renderPlugins();
    };
    el.appendChild(reload);
  }

  async function loadPluginPanel() {
    try {
      const panel = await api("/api/plugins/tandem.activity/panel/activity");
      $("pluginpanel").innerHTML = panel.html || "";
    } catch { $("pluginpanel").textContent = ""; }
  }

  boot();
})();
