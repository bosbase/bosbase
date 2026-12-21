// bosbase-call.js - voice and video calls for BosBase users, in the browser (any WebRTC runtime: Electron, React
// Native WebRTC and Capacitor use the same calls). It sits on top of bosbase-im.js and implements the client side of
// docs/im-calls.md:
//
//   * ringing (incoming / ringing / accepted / rejected / ended) comes as `call` frames of the IM websocket,
//   * the SDP offers and ICE candidates travel through POST /api/im/calls/{id}/signal (the server only relays them),
//   * the media is peer to peer WebRTC, through the TURN server of GET /api/im/calls/config when needed,
//   * in a group call (a mesh) the participant that JOINS offers to everybody already in the call.
//
//   const calls = new Calls(im);
//   calls.on("incoming", (call) => showRing(call));        calls.on("stream", ({ user, stream }) => attach(user, stream));
//   calls.on("ended", ({ call, status }) => hideCall());   await calls.start({ peer: "bob@example.com", media: "video" });

export class Calls {
  /** @param im a connected BosBaseIM; @param opts.getMedia (video) => Promise<MediaStream> overrides the microphone / camera */
  constructor(im, { getMedia } = {}) {
    this.im = im;
    this.sid = "s" + Math.random().toString(36).slice(2, 10); // this session (device): signals are addressed to it
    this.getMedia = getMedia || defaultMedia;
    this.handlers = new Map();
    this.call = null;          // the call we are in or that is ringing for us: the last CallInfo
    this.local = null;         // our MediaStream
    this.peers = new Map();    // user id -> {pc, pending, remote}
    this.streams = new Map();  // user id -> MediaStream
    this.ice = null;
    im.on("call", (f) => this._frame(f));
  }

  on(type, fn) {
    if (!this.handlers.has(type)) this.handlers.set(type, new Set());
    this.handlers.get(type).add(fn);
    return () => this.handlers.get(type).delete(fn);
  }
  _emit(type, data) { for (const fn of this.handlers.get(type) || []) try { fn(data); } catch (e) { console.error(e); } }

  async config() { return (this.ice = this.ice && this.ice.expires * 1000 > Date.now() + 60000 ? this.ice : await this.im.api("GET", "/api/im/calls/config")); }

  // ---- user actions ---------------------------------------------------------------------------------------------

  /** Rings a user (peer: id or e-mail) or a group (conversation). Resolves with the call. */
  async start({ peer, conversation, media = "audio" }) {
    if (this.call) throw new Error("already in a call");
    this.local = await this.getMedia(media === "video");
    let info;
    try { info = await this.im.api("POST", "/api/im/calls", { peer, conversation, media, sid: this.sid }); }
    catch (e) { this._stopLocal(); throw e; }
    this.call = info; this.role = "caller";
    if (info.state === "ended") this._finish(info.id, "busy");
    else this._emit("update", info);
    return info;
  }

  /** Takes a ringing call (or joins a running group call): we offer to everybody already in it. */
  async accept(id = this.call && this.call.id, media) {
    const info = this.call && this.call.id === id ? this.call : await this.im.api("GET", `/api/im/calls/${id}`);
    this.local = await this.getMedia((media || info.media) === "video");
    const res = await this.im.api("POST", `/api/im/calls/${id}/accept`, { sid: this.sid });
    this.call = res; this.role = "joiner";
    this._emit("update", res);
    for (const p of res.participants) if (p.user !== this.im.user) await this._offerTo(p.user);
    return res;
  }

  reject(id = this.call && this.call.id) { const c = this.call; this.call = null; this._emit("dismiss", c); return this.im.api("POST", `/api/im/calls/${id}/reject`, {}); }
  async end(id = this.call && this.call.id) { if (!id) return; await this.im.api("POST", `/api/im/calls/${id}/end`, {}).catch(() => {}); this._finish(id, "ended"); }
  invite(users, id = this.call.id) { return this.im.api("POST", `/api/im/calls/${id}/invite`, { users }); }
  setMuted(muted) { this.local && this.local.getAudioTracks().forEach((t) => (t.enabled = !muted)); }
  setCamera(on) { this.local && this.local.getVideoTracks().forEach((t) => (t.enabled = on)); }

  // ---- frames of the websocket ----------------------------------------------------------------------------------

  async _frame(f) {
    const info = f.call;
    switch (f.action) {
      case "incoming":
        if (this.call && this.call.id !== info.id) { // we are busy (the server normally filters this)
          this.im.api("POST", `/api/im/calls/${info.id}/reject`, {}).catch(() => {});
          return;
        }
        this.call = info; this.role = "callee";
        this.im.api("POST", `/api/im/calls/${info.id}/ringing`, {}).catch(() => {});
        this._emit("incoming", info);
        break;
      case "resume": // the websocket reconnected during a call: take it back and re-offer
        if (!this.call || this.call.id === info.id) { this.call = info; if (this.local) await this.accept(info.id); else this._emit("incoming", info); }
        break;
      case "accepted": case "invited": case "rejected": case "started": case "ringing":
        if (this.call && this.call.id === info.id) { this.call = info; this._emit("update", info); }
        break;
      case "handled": // another device of ours took or declined the call
        if (this.call && this.call.id === (info && info.id) && !this.local) { this.call = null; this._emit("dismiss", info); }
        break;
      case "left": {
        const gone = this.peers.get(f.user);
        if (gone) { gone.pc.close(); this.peers.delete(f.user); this.streams.delete(f.user); this._emit("stream-removed", { user: f.user }); }
        if (this.call && this.call.id === info.id) { this.call = info; this._emit("update", info); }
        break;
      }
      case "ended": this._finish(info.id, f.status, f.duration); break;
      case "signal": await this._signal(f); break;
    }
  }

  _finish(id, status, duration) {
    if (!this.call || this.call.id !== id) return;
    const call = this.call;
    this.call = null;
    for (const p of this.peers.values()) p.pc.close();
    this.peers.clear(); this.streams.clear();
    this._stopLocal();
    this._emit("ended", { call, status, duration });
  }
  _stopLocal() { if (this.local) this.local.getTracks().forEach((t) => t.stop()); this.local = null; }

  // ---- WebRTC ----------------------------------------------------------------------------------------------------

  async _peer(user) {
    let p = this.peers.get(user);
    if (p) return p;
    const cfg = await this.config();
    const pc = new RTCPeerConnection({ iceServers: cfg.iceServers });
    p = { pc, pending: [], remote: false };
    this.peers.set(user, p);
    if (this.local) this.local.getTracks().forEach((t) => pc.addTrack(t, this.local));
    pc.ontrack = (ev) => { const s = ev.streams[0] || new MediaStream([ev.track]); this.streams.set(user, s); this._emit("stream", { user, stream: s }); };
    pc.onicecandidate = (ev) => { if (ev.candidate) this._send(user, { kind: "candidate", candidate: ev.candidate.toJSON() }); };
    pc.onconnectionstatechange = () => this._emit("peer-state", { user, state: pc.connectionState });
    return p;
  }

  _send(user, data) { const id = this.call && this.call.id; if (id) this.im.api("POST", `/api/im/calls/${id}/signal`, { to: user, data }).catch(() => {}); }

  async _offerTo(user) {
    const { pc } = await this._peer(user);
    await pc.setLocalDescription(await pc.createOffer());
    this._send(user, { kind: "offer", sdp: pc.localDescription.sdp });
  }

  async _signal(f) {
    if (f.toSid && f.toSid !== this.sid) return; // addressed to another device of ours
    if (!this.call || this.call.id !== f.id) return;
    // an existing participant has no local media until it accepted: wait for it (the offer of a joiner can come first)
    for (let i = 0; i < 100 && !this.local; i++) await new Promise((r) => setTimeout(r, 50));
    const p = await this._peer(f.from), d = f.data;
    if (d.kind === "offer") {
      await p.pc.setRemoteDescription({ type: "offer", sdp: d.sdp });
      await p.pc.setLocalDescription(await p.pc.createAnswer());
      this._remoteSet(p);
      this._send(f.from, { kind: "answer", sdp: p.pc.localDescription.sdp });
    } else if (d.kind === "answer") {
      await p.pc.setRemoteDescription({ type: "answer", sdp: d.sdp });
      this._remoteSet(p);
    } else if (d.kind === "candidate") {
      if (p.remote) await p.pc.addIceCandidate(d.candidate).catch(() => {}); else p.pending.push(d.candidate);
    }
  }
  _remoteSet(p) { p.remote = true; for (const c of p.pending.splice(0)) p.pc.addIceCandidate(c).catch(() => {}); }
}

// The microphone and camera; without a device (a desktop without a camera, a headless browser, a test) a synthetic
// stream: a tone and an animated canvas, so that a call can still be placed.
async function defaultMedia(video) {
  try { return await navigator.mediaDevices.getUserMedia({ audio: true, video }); } catch { /* no device or denied */ }
  return syntheticMedia(video);
}

export function syntheticMedia(video) {
  const ac = new (window.AudioContext || window.webkitAudioContext)();
  const osc = ac.createOscillator(), gain = ac.createGain(), dest = ac.createMediaStreamDestination();
  osc.frequency.value = 440; gain.gain.value = 0.05; osc.connect(gain); gain.connect(dest); osc.start();
  const stream = new MediaStream(dest.stream.getAudioTracks());
  if (video) {
    const cv = document.createElement("canvas"); cv.width = 320; cv.height = 240;
    const g = cv.getContext("2d"); let n = 0;
    setInterval(() => { g.fillStyle = `hsl(${(n * 5) % 360} 70% 45%)`; g.fillRect(0, 0, 320, 240); g.fillStyle = "#fff"; g.font = "24px sans-serif"; g.fillText("BosBase call " + n++, 30, 125); }, 100);
    cv.captureStream(10).getVideoTracks().forEach((t) => stream.addTrack(t));
  }
  return stream;
}
