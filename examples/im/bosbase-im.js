// bosbase-im.js - a dependency free client for the BosBase instant messaging service.
//
// It runs unchanged in browsers, Node 22+, Deno, Bun, Electron, React Native and any other runtime that has
// `fetch` and `WebSocket`. Copy this single file into your app. It implements the client rules of docs/im-guide.md:
//
//   * every message gets a clientId and is retried until the server confirms it (no loss, no duplicate),
//   * the websocket reconnects with backoff + jitter and a heartbeat watchdog,
//   * after every (re)connect the client catches up with GET /api/im/sync,
//   * incoming messages are confirmed with batched `received` receipts.
//
// Usage:
//   const im = await BosBaseIM.login("https://bosbase.example.com", "alice@example.com", "secret");
//   im.on("message", ({ message }) => console.log(message.sender, message.body));
//   im.connect();
//   await im.send({ peer: "bob@example.com", body: "hello" });

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

export class ApiError extends Error {
  constructor(status, body) {
    super((body && body.message) || `HTTP ${status}`);
    this.status = status;
    this.body = body;
  }
}

export class BosBaseIM {
  /**
   * @param {object} opts
   * @param {string} opts.baseUrl   Site root, without a trailing slash or /api.
   * @param {string} opts.token     A user token (any auth collection except _superusers).
   * @param {string} [opts.collection] Auth collection of the token, used to refresh it (default "users").
   * @param {object} [opts.storage] {getItem,setItem} to keep the sync cursor between runs (default: localStorage or memory).
   */
  constructor({ baseUrl, token, collection = "users", storage, fetchImpl, WebSocketImpl } = {}) {
    this.baseUrl = baseUrl.replace(/\/+$/, "");
    this.token = token;
    this.collection = collection;
    this._fetch = fetchImpl || ((...a) => fetch(...a));
    this._WS = WebSocketImpl || (typeof WebSocket !== "undefined" ? WebSocket : null);
    this._storage = storage || (typeof window !== "undefined" && window.localStorage ? window.localStorage : memoryStorage());
    this._handlers = new Map();
    this._pending = new Map(); // clientId -> {payload, resolve, reject}
    this._receipts = new Map(); // conversation -> highest seq to confirm
    this._receiptTimer = null;
    this._closed = true;
    this._attempt = 0;
    this._ws = null;
    this.status = "offline"; // offline | connecting | online
    this.user = null; // own user id, known after the first "ready"
    this.cursor = Number(this._get("cursor") || 0);
  }

  /** Signs in with a password and returns a ready client. */
  static async login(baseUrl, identity, password, collection = "users", opts = {}) {
    const base = baseUrl.replace(/\/+$/, "");
    const res = await fetch(`${base}/api/collections/${collection}/auth-with-password`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ identity, password }),
    });
    const body = await res.json().catch(() => ({}));
    if (!res.ok) throw new ApiError(res.status, body);
    const im = new BosBaseIM({ baseUrl: base, token: body.token, collection, ...opts });
    im.user = body.record && body.record.id;
    im.record = body.record;
    return im;
  }

  // ---- events -----------------------------------------------------------------------------------------------
  // Events: status, ready, message, receipt, mark, typing, presence, reaction, conversation, announcement,
  //   announcement_removed, chat_request, chat_request_accepted, e2ee_*, auth_expired, "*" (every frame). `message` fires for a new, edited or deleted
  //   message and also for the changes found by a sync: treat it as an upsert by `message.id`.

  on(type, fn) {
    if (!this._handlers.has(type)) this._handlers.set(type, new Set());
    this._handlers.get(type).add(fn);
    return () => this._handlers.get(type).delete(fn);
  }

  _emit(type, data) {
    for (const t of [type, "*"]) {
      for (const fn of this._handlers.get(t) || []) {
        try { fn(data, type); } catch (e) { console.error("im handler", e); }
      }
    }
  }

  // ---- HTTP -------------------------------------------------------------------------------------------------

  async api(method, path, body, { retried = false } = {}) {
    const res = await this._fetch(this.baseUrl + path, {
      method,
      headers: { Authorization: this.token, ...(body !== undefined ? { "Content-Type": "application/json" } : {}) },
      body: body !== undefined ? JSON.stringify(body) : undefined,
    });
    if (res.status === 401 && !retried && (await this.refreshToken())) return this.api(method, path, body, { retried: true });
    if (res.status === 401) this._emit("auth_expired", {});
    const text = await res.text();
    let data = {};
    try { data = text ? JSON.parse(text) : {}; } catch { /* not JSON */ }
    if (!res.ok) {
      const err = new ApiError(res.status, data);
      err.retryAfter = Number(res.headers.get("Retry-After") || 0);
      throw err;
    }
    return data;
  }

  async refreshToken() {
    try {
      const res = await this._fetch(`${this.baseUrl}/api/collections/${this.collection}/auth-refresh`, {
        method: "POST",
        headers: { Authorization: this.token },
      });
      if (!res.ok) return false;
      const body = await res.json();
      this.token = body.token;
      this._emit("token", { token: this.token });
      return true;
    } catch { return false; }
  }

  // ---- conversations and messages ----------------------------------------------------------------------------

  async conversations(query = "") { return (await this.api("GET", "/api/im/conversations" + query)).items; }
  conversation(id) { return this.api("GET", `/api/im/conversations/${id}`); }
  /** Opens (or creates) the direct conversation with a user id or e-mail. */
  open(peer, encrypted = false) { return this.api("POST", "/api/im/conversations", { peer, encrypted }); }
  createGroup(name, members = [], description = "") { return this.api("POST", "/api/im/groups", { name, description, members }); }
  addMembers(id, users) { return this.api("POST", `/api/im/conversations/${id}/members`, { users }); }
  removeMember(id, user) { return this.api("DELETE", `/api/im/conversations/${id}/members/${user}`); }
  leave(id) { return this.api("POST", `/api/im/conversations/${id}/leave`, {}); }
  update(id, patch) { return this.api("PATCH", `/api/im/conversations/${id}`, patch); }

  /** Messages of a conversation, oldest first. opts: {before, after, limit}. */
  async messages(id, opts = {}) {
    const q = new URLSearchParams(Object.entries(opts).filter(([, v]) => v !== undefined)).toString();
    return (await this.api("GET", `/api/im/conversations/${id}/messages${q ? "?" + q : ""}`)).items;
  }

  /**
   * Sends a text message. Returns {clientId, promise}: show the message as "sending" at once, the promise resolves
   * with the stored message. The send is retried (same clientId) on network errors, 429 and 503 until it succeeds or
   * the server rejects it for good (400/403/404 -> the promise rejects).
   */
  send({ conversation, peer, body, replyTo, metadata, encrypted }) {
    const clientId = (globalThis.crypto && crypto.randomUUID) ? crypto.randomUUID() : `${Date.now()}-${Math.random().toString(16).slice(2)}`;
    const payload = { body, clientId, ...(replyTo ? { replyTo } : {}), ...(metadata ? { metadata } : {}) };
    let path;
    if (conversation) path = `/api/im/conversations/${conversation}/messages`;
    else { path = "/api/im/send"; payload.peer = peer; if (encrypted) payload.encrypted = true; }
    const promise = new Promise((resolve, reject) => {
      this._pending.set(clientId, { reject });
      this._deliver(clientId, path, payload).then(resolve, reject).finally(() => this._pending.delete(clientId));
    });
    return { clientId, promise };
  }

  async _deliver(clientId, path, payload) {
    for (let attempt = 0; ; attempt++) {
      if (!this._pending.has(clientId)) throw new Error("cancelled");
      try {
        const msg = await this.api("POST", path, payload);
        this._emit("sent", { clientId, message: msg });
        return msg;
      } catch (e) {
        const retryable = !(e instanceof ApiError) || e.status === 429 || e.status === 503 || e.status >= 500;
        if (!retryable) throw e;
        this._emit("send_retry", { clientId, attempt, error: e });
        await sleep(Math.max((e.retryAfter || 0) * 1000, backoff(attempt, 500, 15000)));
      }
    }
  }

  edit(id, body) { return this.api("PATCH", `/api/im/messages/${id}`, { body }); }
  retract(id) { return this.api("DELETE", `/api/im/messages/${id}`); }
  react(id, emoji) { return emoji ? this.api("PUT", `/api/im/messages/${id}/reaction`, { emoji }) : this.api("DELETE", `/api/im/messages/${id}/reaction`); }
  markRead(conversation, seq) { return this.api("POST", `/api/im/conversations/${conversation}/read`, seq ? { seq } : {}); }
  typing(conversation, state = "composing") {
    const now = Date.now();
    if (state === "composing" && now - (this._lastTyping || 0) < 3000) return; // at most every 3 seconds
    this._lastTyping = now;
    this._wsSend({ type: "typing", conversation, state });
  }
  announcements() { return this.api("GET", "/api/im/announcements"); }
  ackAnnouncement(id) { return this.api("POST", `/api/im/announcements/${id}/read`, {}); }

  // ---- channels (publish / subscribe) ---------------------------------------------------------------------------
  // A channel is a conversation where only the owner and the admins post. Subscribers receive the posts as normal
  // "message" events, read the history with messages(channel.id), see them in sync() after a disconnection, and
  // mute / archive / unread like any conversation. A channel is addressed by its id or its slug.

  /** Creates a channel: {name, slug?, description?, public? (default true)}. */
  createChannel(opts) { return this.api("POST", "/api/im/channels", opts); }
  /** Finds public channels: {q, owner, sort: "popular", limit, offset}. Returns channel cards with `subscribed`. */
  async discoverChannels(opts = {}) {
    const q = new URLSearchParams(Object.entries(opts).filter(([, v]) => v !== undefined && v !== "")).toString();
    return (await this.api("GET", "/api/im/channels" + (q ? "?" + q : ""))).items;
  }
  channelInfo(ref) { return this.api("GET", `/api/im/channels/${encodeURIComponent(ref)}`); }
  /** Subscribes (a private channel needs its invite code). Returns the conversation. */
  subscribe(ref, code) { return this.api("POST", `/api/im/channels/${encodeURIComponent(ref)}/subscribe`, code ? { code } : {}); }
  unsubscribe(ref) { return this.api("DELETE", `/api/im/channels/${encodeURIComponent(ref)}/subscribe`); }
  /** The channels you subscribe to (and your own), as conversations with kind "channel". */
  async subscriptions() { return (await this.api("GET", "/api/im/conversations?kind=channel")).items; }
  /** Posts to a channel you publish to: {body, metadata?, clientId?}. The same clientId makes a retry safe. */
  publish(ref, { body, metadata, clientId = (globalThis.crypto && crypto.randomUUID ? crypto.randomUUID() : `${Date.now()}-${Math.random()}`) }) {
    return this.api("POST", `/api/im/channels/${encodeURIComponent(ref)}/publish`, { body, metadata, clientId });
  }
  /** The subscribers (publishers only): {items, total}. */
  subscribers(ref, { limit, offset } = {}) {
    const q = new URLSearchParams(Object.entries({ limit, offset }).filter(([, v]) => v !== undefined)).toString();
    return this.api("GET", `/api/im/channels/${encodeURIComponent(ref)}/subscribers${q ? "?" + q : ""}`);
  }
  updateChannel(ref, patch) { return this.api("PATCH", `/api/im/channels/${encodeURIComponent(ref)}`, patch); }
  /** A new invite code for the channel (the old one stops working). */
  async inviteCode(ref) { return (await this.api("POST", `/api/im/channels/${encodeURIComponent(ref)}/invite`, {})).code; }
  revokeInvite(ref) { return this.api("DELETE", `/api/im/channels/${encodeURIComponent(ref)}/invite`); }
  deleteChannel(ref) { return this.api("DELETE", `/api/im/channels/${encodeURIComponent(ref)}`); }
  /** Your own feed (a public channel made on first use): what you post there is received by your followers. */
  feed() { return this.api("GET", "/api/im/feed"); }
  /** Follows a user: subscribes to their feed. */
  follow(user) { return this.api("POST", `/api/im/users/${encodeURIComponent(user)}/follow`, {}); }
  unfollow(user) { return this.api("DELETE", `/api/im/users/${encodeURIComponent(user)}/follow`); }

  // ---- offline push -----------------------------------------------------------------------------------------
  // When no client of the user is connected, a new message (not muted) or an incoming call is sent to the push
  // destinations of the user: a browser / PWA Web Push subscription, or a webhook (ntfy, Gotify, Bark, a bridge).

  /** {enabled, vapidPublicKey, preview, kinds}. */
  pushConfig() { return this.api("GET", "/api/im/push/config"); }
  pushDevices() { return this.api("GET", "/api/im/push/devices").then((r) => r.items); }
  /** Registers a destination: {kind: "webhook", endpoint, format?: "json"|"text", secret?, label?, preview?} or
   *  {kind: "webpush", endpoint, keys: {p256dh, auth}, label?, preview?} (what PushSubscription.toJSON() gives). */
  registerPush(device) { return this.api("PUT", "/api/im/push/devices", device); }
  removePush(id) { return this.api("DELETE", `/api/im/push/devices/${id}`); }
  /** Sends a test notification to every destination: [{device, kind, ok, status, error}]. */
  testPush() { return this.api("POST", "/api/im/push/test", {}).then((r) => r.items); }
  /**
   * Browser: asks for the permission, subscribes this browser with the PushManager and registers it. Needs a service
   * worker that shows the notifications (see sw.js) and a secure context (https or localhost).
   * @param {ServiceWorkerRegistration} registration  eg. await navigator.serviceWorker.register("sw.js")
   */
  async enableWebPush(registration, { label = "", preview } = {}) {
    if (typeof Notification === "undefined" || !registration || !registration.pushManager) throw new Error("This browser has no Web Push.");
    if ((await Notification.requestPermission()) !== "granted") throw new Error("The notifications are blocked.");
    const cfg = await this.pushConfig();
    if (!cfg.enabled) throw new Error("Offline push is off on this server.");
    const key = Uint8Array.from(atob(cfg.vapidPublicKey.replace(/-/g, "+").replace(/_/g, "/")), (c) => c.charCodeAt(0));
    const sub = (await registration.pushManager.getSubscription()) || (await registration.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key }));
    const j = sub.toJSON();
    return this.registerPush({ kind: "webpush", endpoint: j.endpoint, keys: j.keys, label: label || navigator.userAgent.slice(0, 60), preview });
  }

  // ---- chat settings and chat requests ---------------------------------------------------------------------
  // A user can ask for approval: strangers must then send a chat request (and wait until it is accepted) before they
  // can start a chat. Opening a chat with such a user answers 403 with code "approval_required". The setting of the
  // user wins over the server default (IM_CHAT_APPROVAL_DEFAULT, off unless set).

  /** {chatApproval, default}: the effective setting; default is true when the server default applies. */
  chatSettings() { return this.api("GET", "/api/im/settings"); }
  /** true: strangers must send a request; false: anybody may chat; null: back to the server default. */
  setChatApproval(on) { return this.api("PUT", "/api/im/settings", { chatApproval: on }); }
  /** Asks a user (id or e-mail) for a chat. {status: "open" | "pending" | "accepted", request?, conversation?}:
   *  "open" means no approval is needed and the chat is ready. */
  requestChat(user, note = "") { return this.api("POST", "/api/im/chat-requests", { user, note }); }
  /** direction: "incoming" | "outgoing" | undefined; status: "pending" | "accepted" | "declined". */
  chatRequests({ direction, status } = {}) {
    const q = new URLSearchParams(); if (direction) q.set("direction", direction); if (status) q.set("status", status);
    return this.api("GET", "/api/im/chat-requests" + (q.size ? "?" + q : "")).then((r) => r.items);
  }
  /** Accepts a request sent to you: the chat is opened for both. Returns {status, request, conversation}. */
  acceptChatRequest(id) { return this.api("POST", `/api/im/chat-requests/${id}/accept`, {}); }
  declineChatRequest(id) { return this.api("POST", `/api/im/chat-requests/${id}/decline`, {}); }
  /** Withdraws a request you sent. */
  cancelChatRequest(id) { return this.api("DELETE", `/api/im/chat-requests/${id}`); }

  // ---- connection ------------------------------------------------------------------------------------------

  connect() {
    if (!this._closed) return;
    this._closed = false;
    this._open();
    if (typeof window !== "undefined" && window.addEventListener) {
      this._onNet = () => { if (this.status !== "online") { this._attempt = 0; this._open(); } };
      window.addEventListener("online", this._onNet);
    }
  }

  close() {
    this._closed = true;
    clearTimeout(this._retryTimer);
    clearInterval(this._pingTimer);
    clearInterval(this._watchdog);
    if (this._onNet) window.removeEventListener("online", this._onNet);
    for (const p of this._pending.values()) p.reject(new Error("closed"));
    this._pending.clear();
    if (this._ws) try { this._ws.close(); } catch { /* ignore */ }
    this._setStatus("offline");
  }

  _setStatus(s) { if (s !== this.status) { this.status = s; this._emit("status", { status: s }); } }

  _open() {
    if (this._closed || (this._ws && this._ws.readyState <= 1)) return;
    this._setStatus("connecting");
    const url = this.baseUrl.replace(/^http/, "ws") + "/api/im/ws?token=" + encodeURIComponent(this.token);
    const ws = new this._WS(url);
    this._ws = ws;
    ws.onmessage = (ev) => {
      this._lastFrame = Date.now();
      let f;
      try { f = JSON.parse(typeof ev.data === "string" ? ev.data : String(ev.data)); } catch { return; }
      this._frame(f);
    };
    ws.onclose = () => {
      if (this._ws !== ws) return;
      clearInterval(this._pingTimer);
      clearInterval(this._watchdog);
      this._setStatus("offline");
      if (this._closed) return;
      this._retryTimer = setTimeout(() => this._open(), backoff(this._attempt++, 1000, 30000));
    };
    ws.onerror = () => { /* onclose follows */ };
  }

  _wsSend(obj) {
    if (this._ws && this._ws.readyState === 1) { this._ws.send(JSON.stringify(obj)); return true; }
    return false;
  }

  _frame(f) {
    switch (f.type) {
      case "ready": {
        this.user = f.user;
        this._attempt = 0;
        this._setStatus("online");
        const ping = Math.min(f.pingInterval || 30, 25) * 1000;
        const idle = (f.idleTimeout || 75) * 1000;
        this._pingTimer = setInterval(() => this._wsSend({ type: "ping" }), ping);
        this._watchdog = setInterval(() => { if (Date.now() - this._lastFrame > idle) try { this._ws.close(); } catch { /* ignore */ } }, 5000);
        this._emit("ready", f);
        this.catchUp(f.rev).catch((e) => this._emit("sync_error", { error: e }));
        return;
      }
      case "message": case "edit": case "retract":
        this._seen(f.message);
        this._emit("message", { message: f.message, source: "push", event: f.type });
        return;
      case "pong": return;
      default: this._emit(f.type, f);
    }
  }

  _seen(m) {
    if (m.rev > this.cursor) { this.cursor = m.rev; this._set("cursor", String(m.rev)); }
    if (m.sender && m.sender !== this.user && m.seq) this._confirm(m.conversation, m.seq);
  }

  /** Loads what changed since the last cursor (call it yourself after the app comes to the foreground). */
  async catchUp(readyRev) {
    if (!this.cursor) { // first install: the baseline is "now", history is loaded by conversations()/messages()
      this.cursor = readyRev || (await this.api("GET", "/api/im/sync")).cursor;
      this._set("cursor", String(this.cursor));
      this._emit("synced", { baseline: true, cursor: this.cursor });
      return;
    }
    for (;;) {
      const r = await this.api("GET", `/api/im/sync?after=${this.cursor}`);
      for (const m of r.items) { this._seen(m); this._emit("message", { message: m, source: "sync", event: "sync" }); }
      if (r.cursor > this.cursor) { this.cursor = r.cursor; this._set("cursor", String(r.cursor)); }
      if (!r.hasMore) break;
    }
    this._emit("synced", { baseline: false, cursor: this.cursor });
  }

  // Delivery receipts: batched, at most every 200ms, highest seq per conversation.
  _confirm(conversation, seq) {
    if (seq > (this._receipts.get(conversation) || 0)) this._receipts.set(conversation, seq);
    if (this._receiptTimer) return;
    this._receiptTimer = setTimeout(() => {
      this._receiptTimer = null;
      for (const [c, s] of this._receipts) {
        if (!this._wsSend({ type: "received", conversation: c, seq: s })) {
          this.api("POST", `/api/im/conversations/${c}/received`, { seq: s }).catch(() => {});
        }
      }
      this._receipts.clear();
    }, 200);
  }

  _get(k) { try { return this._storage.getItem("bosbase-im:" + this.baseUrl + ":" + k); } catch { return null; } }
  _set(k, v) { try { this._storage.setItem("bosbase-im:" + this.baseUrl + ":" + k, v); } catch { /* ignore */ } }
}

function backoff(attempt, base, max) {
  const d = Math.min(max, base * 2 ** attempt);
  return d / 2 + Math.random() * (d / 2); // equal jitter
}

function memoryStorage() {
  const m = new Map();
  return { getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => m.set(k, v) };
}

/** Message status helper: "sending" | "sent" | "delivered" | "read" for a message of the current user. */
export function tickOf(message, conversation) {
  if (message.pending) return "sending";
  if (conversation.readSeq >= message.seq) return "read";
  if (conversation.deliveredSeq >= message.seq) return "delivered";
  return "sent";
}
