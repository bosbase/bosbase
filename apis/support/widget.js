/*
 * BosBase support chat widget. Served by your BosBase server at /api/im/support/widget.js; add it to any page:
 *
 *   <script src="https://your-bosbase.example.com/api/im/support/widget.js" async
 *           data-title="Support" data-color="#4f46e5" data-greeting-hint="Ask us anything"></script>
 *
 * Options (data attributes): data-title, data-subtitle, data-color, data-placeholder, data-position (right | left),
 * data-open (true: open on load), data-name (a name for the visitor), data-hide-disclaimer (true).
 * API: window.BosBaseSupport.open() / .close() / .toggle().
 * The button only appears when the server has the support chat on (IM_SUPPORT=true).
 */
(function () {
  "use strict";
  var script = document.currentScript || document.querySelector('script[src*="/api/im/support/widget.js"]');
  if (!script || window.BosBaseSupport) return;
  var BASE = new URL(script.src).origin;
  var d = script.dataset;
  var KEY = "bosbase-support:" + BASE;
  var state = { s: null, open: false, msgs: [], typing: false, unread: 0, ws: null, closed: false, offline: false };
  var els = {};

  function load() { try { var v = JSON.parse(localStorage.getItem(KEY) || "null"); return v && v.token && v.conversation ? v : null; } catch (e) { return null; } }
  function save(s) { try { localStorage.setItem(KEY, JSON.stringify(s)); } catch (e) { /* private mode */ } }
  function forget() { try { localStorage.removeItem(KEY); } catch (e) { /* ignore */ } }

  function api(method, path, body) {
    var h = { "Content-Type": "application/json" };
    if (state.s) h.Authorization = state.s.token;
    return fetch(BASE + path, { method: method, headers: h, body: body ? JSON.stringify(body) : undefined }).then(function (r) {
      if (!r.ok) { var e = new Error("HTTP " + r.status); e.status = r.status; throw e; }
      return r.json();
    });
  }

  function add(m) {
    var i = -1;
    for (var k = 0; k < state.msgs.length; k++) { var x = state.msgs[k]; if (x.id === m.id || (m.clientId && x.clientId === m.clientId)) { i = k; break; } }
    if (i >= 0) { m.pending = false; Object.assign(state.msgs[i], m); } else state.msgs.push(m);
    state.msgs.sort(function (a, b) { return a.created && b.created ? (a.created < b.created ? -1 : a.created > b.created ? 1 : 0) : 0; });
    if (state.s && m.sender !== state.s.user.id) { state.typing = false; if (!state.open) state.unread++; }
    render();
  }

  function history() {
    return api("GET", "/api/im/conversations/" + state.s.conversation + "/messages?limit=100").then(function (r) { (r.items || []).forEach(add); });
  }

  function connect() {
    if (!state.s || state.closed) return;
    var s = state.s, ws = new WebSocket(BASE.replace(/^http/, "ws") + "/api/im/ws?token=" + encodeURIComponent(s.token));
    state.ws = ws;
    ws.onopen = function () { state.offline = false; render(); history().catch(function () {}); };
    ws.onmessage = function (ev) {
      try {
        var f = JSON.parse(ev.data);
        if (f.type === "message" && f.message && f.message.conversation === s.conversation) add(f.message);
        else if (f.type === "typing" && f.conversation === s.conversation && f.user !== s.user.id) {
          state.typing = f.state === "composing"; render();
          clearTimeout(state.tt); state.tt = setTimeout(function () { state.typing = false; render(); }, 20000);
        }
      } catch (e) { /* ignore */ }
    };
    ws.onclose = function () { if (state.ws !== ws || state.closed) return; state.offline = true; render(); setTimeout(connect, 3000); };
  }

  function start() {
    if (state.s || state.starting) return state.starting;
    var saved = load(), headers = { "Content-Type": "application/json" };
    if (saved) headers.Authorization = saved.token;
    var body = JSON.stringify({ name: d.name || undefined, page: location.href.slice(0, 300) });
    function call(h) { return fetch(BASE + "/api/im/support/session", { method: "POST", headers: h, body: body }); }
    state.starting = call(headers).then(function (r) {
      if (!r.ok && saved) { forget(); return call({ "Content-Type": "application/json" }); }
      return r;
    }).then(function (r) {
      if (!r.ok) throw new Error("HTTP " + r.status);
      return r.json();
    }).then(function (s) { state.s = s; save(s); return history(); }).then(connect).catch(function () {
      state.error = "The chat is not available right now."; render();
    }).then(function () { state.starting = null; render(); });
    return state.starting;
  }

  function send() {
    var body = els.input.value.trim();
    if (!body || !state.s) return;
    els.input.value = "";
    var cid = "w" + Date.now().toString(36) + Math.random().toString(36).slice(2, 6);
    state.msgs.push({ id: "tmp-" + cid, clientId: cid, sender: state.s.user.id, body: body, pending: true, created: new Date().toISOString() });
    render();
    api("POST", "/api/im/conversations/" + state.s.conversation + "/messages", { body: body, clientId: cid }).then(add).catch(function (e) {
      state.msgs.forEach(function (m) { if (m.clientId === cid) { m.failed = true; m.pending = false; } });
      if (e.status === 401) { forget(); state.s = null; }
      render();
    });
  }

  var CSS = ":host{all:initial}*{box-sizing:border-box}" +
    ".w{position:fixed;bottom:20px;z-index:2147483000;font:14px/1.45 system-ui,-apple-system,Segoe UI,sans-serif;--bg:#fff;--fg:#14171c;--muted:#6b7280;--line:#e5e7eb;--bubble:#f3f4f6}" +
    "@media (prefers-color-scheme:dark){.w{--bg:#16181d;--fg:#eceef2;--muted:#9aa1ad;--line:#2a2e36;--bubble:#23262d}}" +
    ".panel[hidden]{display:none}.panel{width:360px;max-width:calc(100vw - 24px);height:520px;max-height:calc(100vh - 100px);background:var(--bg);color:var(--fg);border:1px solid var(--line);border-radius:14px;box-shadow:0 12px 40px rgba(0,0,0,.25);display:flex;flex-direction:column;overflow:hidden;margin-bottom:12px}" +
    ".head{padding:12px 14px;border-bottom:1px solid var(--line);display:flex;justify-content:space-between;align-items:center}.head b{display:block}.head small{color:var(--muted)}" +
    ".x{background:none;border:0;color:var(--muted);font-size:22px;cursor:pointer}" +
    ".list{flex:1;overflow-y:auto;padding:12px;display:flex;flex-direction:column;gap:8px}" +
    ".m{max-width:82%;padding:8px 11px;border-radius:12px;white-space:pre-wrap;word-break:break-word;background:var(--bubble)}.m a{color:inherit;text-decoration:underline}" +
    ".m.me{align-self:flex-end;background:var(--c);color:#fff}.m.fail{opacity:.6;outline:1px solid #ef4444}.m.pend{opacity:.7}" +
    ".note{font-size:12px;color:var(--muted);text-align:center}" +
    ".form{display:flex;gap:8px;padding:10px;border-top:1px solid var(--line)}" +
    "textarea{flex:1;resize:none;height:40px;max-height:96px;border:1px solid var(--line);border-radius:10px;padding:9px 10px;font:inherit;background:var(--bg);color:var(--fg)}" +
    ".send{border:0;border-radius:10px;background:var(--c);color:#fff;padding:0 14px;font-weight:600;cursor:pointer}.send:disabled{opacity:.5;cursor:default}" +
    ".fab{width:56px;height:56px;border-radius:50%;border:0;background:var(--c);color:#fff;cursor:pointer;box-shadow:0 6px 20px rgba(0,0,0,.3);position:relative;display:flex;align-items:center;justify-content:center}" +
    ".fab svg{width:26px;height:26px}.badge{position:absolute;top:-4px;right:-4px;background:#ef4444;color:#fff;border-radius:10px;font-size:11px;min-width:18px;height:18px;display:flex;align-items:center;justify-content:center;padding:0 4px}" +
    ".dots span{display:inline-block;width:6px;height:6px;margin:0 2px;border-radius:50%;background:var(--muted);animation:b 1s infinite}.dots span:nth-child(2){animation-delay:.15s}.dots span:nth-child(3){animation-delay:.3s}" +
    "@keyframes b{0%,80%,100%{opacity:.25}40%{opacity:1}}";

  function linkify(text, parent) {
    var re = /(https?:\/\/[^\s<>"')]+)/g, last = 0, m;
    while ((m = re.exec(text))) {
      parent.appendChild(document.createTextNode(text.slice(last, m.index)));
      var a = document.createElement("a"); a.href = m[1]; a.target = "_blank"; a.rel = "noopener noreferrer"; a.textContent = m[1]; parent.appendChild(a);
      last = m.index + m[1].length;
    }
    parent.appendChild(document.createTextNode(text.slice(last)));
  }

  function build() {
    var host = document.createElement("div");
    host.setAttribute("data-bosbase-support", "");
    var root = host.attachShadow({ mode: "open" });
    var side = d.position === "left" ? "left" : "right";
    root.innerHTML = "<style>" + CSS + "</style><div class='w' style='" + side + ":20px;--c:" + (d.color || "#4f46e5").replace(/[^#\w(),.% -]/g, "") + "'>" +
      "<div class='panel' hidden><div class='head'><div><b></b><small></small></div><button class='x' aria-label='Close'>×</button></div>" +
      "<div class='list'></div><form class='form'><textarea maxlength='2000'></textarea><button class='send' type='submit'>Send</button></form></div>" +
      "<button class='fab' aria-label='Open support chat'><svg viewBox='0 0 24 24' fill='none' stroke='currentColor' stroke-width='2' stroke-linecap='round' stroke-linejoin='round'><path d='M21 15a2 2 0 0 1-2 2H8l-5 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z'/></svg></button></div>";
    els.w = root.querySelector(".w"); els.panel = root.querySelector(".panel"); els.title = root.querySelector("b"); els.sub = root.querySelector("small");
    els.list = root.querySelector(".list"); els.input = root.querySelector("textarea"); els.sendBtn = root.querySelector(".send"); els.fab = root.querySelector(".fab");
    els.title.textContent = d.title || "Support"; els.input.placeholder = d.placeholder || "Write a message…";
    root.querySelector(".x").onclick = function () { api_.close(); };
    els.fab.onclick = function () { api_.toggle(); };
    root.querySelector(".form").onsubmit = function (e) { e.preventDefault(); send(); };
    els.input.onkeydown = function (e) { if (e.key === "Enter" && !e.shiftKey) { e.preventDefault(); send(); } };
    document.body.appendChild(host);
  }

  function render() {
    if (!els.w) return;
    els.panel.hidden = !state.open;
    els.sub.textContent = state.offline ? "Reconnecting…" : (d.subtitle || (state.s && state.s.agent ? state.s.agent.name : ""));
    var old = els.fab.querySelector(".badge"); if (old) old.remove();
    if (state.unread && !state.open) { var b = document.createElement("span"); b.className = "badge"; b.textContent = state.unread; els.fab.appendChild(b); }
    if (!state.open) return;
    els.list.textContent = "";
    if (state.error) { var n = document.createElement("div"); n.className = "note"; n.textContent = state.error; els.list.appendChild(n); }
    state.msgs.forEach(function (m) {
      var div = document.createElement("div"), mine = state.s && m.sender === state.s.user.id;
      div.className = "m" + (mine ? " me" : "") + (m.failed ? " fail" : "") + (m.pending ? " pend" : "");
      linkify(m.body || "", div); els.list.appendChild(div);
    });
    if (state.typing) { var t = document.createElement("div"); t.className = "m dots"; t.innerHTML = "<span></span><span></span><span></span>"; els.list.appendChild(t); }
    if (d.hideDisclaimer !== "true" && d.hideDisclaimer !== "") { /* the disclaimer is shown only when the server says an AI answers */
      if (state.s && state.s.ai) { var q = document.createElement("div"); q.className = "note"; q.textContent = "Answers are written by an AI and may be wrong."; els.list.appendChild(q); }
    }
    els.list.scrollTop = els.list.scrollHeight;
  }

  var api_ = {
    open: function () { state.open = true; state.unread = 0; render(); start().then(function () { render(); els.input.focus(); }); },
    close: function () { state.open = false; render(); },
    toggle: function () { state.open ? api_.close() : api_.open(); },
  };
  window.BosBaseSupport = api_;

  function init() {
    fetch(BASE + "/api/im/support/status").then(function (r) {
      if (!r.ok) return;
      build();
      if (d.open === "true") api_.open();
      else if (load()) start().then(render); // a returning visitor: resume quietly so that the unread badge works
    }).catch(function () { /* the server is not reachable: no button */ });
  }
  if (document.body) init(); else document.addEventListener("DOMContentLoaded", init);
})();
