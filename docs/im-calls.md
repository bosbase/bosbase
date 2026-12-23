# Voice and video calls

BosBase users can call each other: **one to one** and **several users in one call** (a group call), voice or video,
from a browser, a phone app, a desktop app or an agent. Nothing to install: the signaling is part of the instant
messaging service ([im-guide.md](im-guide.md)), and the call is recorded in the conversation ("Missed video call",
"Voice call, 3:12").

The media is [WebRTC](https://webrtc.org/): encrypted peer to peer (DTLS-SRTP), it does **not** go through the
application server. The server rings the participants, relays the SDP / ICE messages, hands out the STUN / TURN servers
and keeps the call state.

## Design and references

| Question | Choice | Why / reference |
|---|---|---|
| Ringing and call states | XEP-0353 Jingle Message Initiation: `propose` (start), `ringing`, `proceed` (accept), `reject`, `retract` (cancel), `finish` (end) | The XMPP way to ring a contact before any media is negotiated, so a callee that is woken up (or on another device) can decide first. Also used by Conversations. |
| 1:1 and small group media | **Mesh**: every participant sends to every other one, up to `CALLS_MESH_MAX` (4) people | No media server to run, lowest latency, end to end encrypted by construction. The cost is upload bandwidth growing with the group. |
| Larger group media | An **SFU** ([LiveKit](https://github.com/livekit/livekit), Go, built on [Pion](https://github.com/pion/webrtc)): the server only issues the access token | Writing and operating an SFU is a project of its own (a Pion based SFU takes a year to harden); LiveKit is the maintained open source one, with SDKs for every platform. Optional: without it groups are limited to the mesh size. |
| NAT traversal | STUN plus TURN with **ephemeral credentials** (the TURN REST API, `username = <expiry>:<user>`, `credential = HMAC-SHA1(secret, username)`) | The coturn `use-auth-secret` scheme: a leaked credential expires by itself and no user database is needed. An embedded TURN server ([pion/turn](https://github.com/pion/turn)) works out of the box, or point to a coturn. |
| State | In memory, per node; only the call records are stored | A call lasts minutes. A restart ends the calls (the clients see the websocket close). |

## Enable the calls

Voice and video calls are **off by default**. Set `CALLS_AUDIO_ENABLED=true` and / or `CALLS_VIDEO_ENABLED=true` and
restart. `GET /api/im/calls/config` tells a client what is on (`audio`, `video`), so it can hide the buttons. While both
are off no TURN credentials are given and the embedded TURN server does not start.

## Concepts

* A **call** belongs to a conversation: a direct conversation (1:1 call) or a group (every member is rung).
  `media` is `audio` or `video`; `mode` is `mesh` or `sfu`.
* A user is in **one call at a time**. A second incoming call is answered `busy` at once; starting a call while in one is
  `409`.
* **State**: `ringing` (nobody accepted yet), `active` (at least one callee accepted), `ended`.
* A **participant** is a user that accepted (or started) the call, with the `sid` of the session (device) that took it.
  Other devices of the same user stop ringing (`handled`).
* **End status** (in the call record and the `ended` event): `ended`, `missed` (nobody answered in `CALLS_RING_SECONDS`),
  `declined`, `cancelled` (the caller hung up while ringing), `busy`, `failed` (a participant lost its connection).

## Lifecycle

```
caller                        server                          callee
  | POST /api/im/calls ------> |  ringing, timer 45 s            |
  |   {peer|conversation,      | ------ call:incoming ---------> |  show the ring screen
  |    media, sid}             | <----- POST .../ringing ------- |
  | <-- call:ringing --------- |                                  |
  |                            | <----- POST .../accept {sid} -- |  getUserMedia
  | <-- call:accepted -------- |                                  |
  | <======== POST .../signal (offer / answer / candidate), relayed ========> |   (the joiner offers)
  | <=================== WebRTC media, peer to peer ====================>     |
  | POST .../end ------------> | ------ call:ended ------------> |  + a call record in the conversation
```

The participant that **joins** offers to **everybody already in the call**: in a 1:1 call the callee offers to the
caller, in a group call a late joiner offers to all. Everybody else just answers, so there is never a glare (two
simultaneous offers).

## Websocket events

All events are frames `{"type": "call", "action": ..., "call": <call>}` of `/api/im/ws`:

| `action` | Meaning | Extra fields |
|---|---|---|
| `incoming` | A call rings for you (also replayed when you connect while a call rings, and when you are invited into a running call) | `inviter` |
| `started` | You started a call on another device | |
| `ringing` | The callee's device rings | `user` |
| `accepted` | A user joined: offer to them if you are the joiner, otherwise wait for their offer | `user`, `sid` |
| `rejected` | A callee declined (a group call goes on) | `user` |
| `handled` | Another device of yours took or declined the call: stop ringing | `user`, `reason` |
| `invited` | More members are being rung | `users` |
| `left` | A participant left or lost its connection | `user`, `reason` (`left`, `disconnected`) |
| `signal` | A signaling message for you: `data` is what the other side sent | `id` (call), `from`, `sid`, `toSid` (ignore it when it is not your session), `data` |
| `resume` | You reconnected while in a call: take it back (`accept` again re-announces your session; re-offer) | |
| `ended` | The call is over | `status`, `duration` (seconds) |

A **call** object: `{id, conversation, kind (direct|group), media, mode, caller, state, participants: [{user, sid,
joined}], invited: [users still ringing], created, answered, ringSeconds, calleeOnline}`. `calleeOnline: false` means
nobody invited is connected: show "calling" instead of "ringing" (it still rings if they connect in time).

The same actions can be sent over the websocket as `{"type": "call", "action": "start|accept|reject|end|ringing|signal|invite",
"ref": "...", ...fields}`; the answer is an `ack` with the result.

## HTTP routes

All need a user token. Errors: `400`, `403` (blocked), `404`, `409` (already in a call), `429`.

| Route | Description |
|---|---|
| `GET /api/im/calls/config` | `{iceServers, meshMax, sfu, ringSeconds, expires}`: STUN / TURN servers with **temporary** TURN credentials (refresh when `expires` is near). |
| `POST /api/im/calls` | Start. `{"peer": "<id or e-mail>" \| "conversation": "<id>", "media": "audio\|video", "sid": "<your session id>"}`. Returns the call. A busy callee in a 1:1 call returns it with `state: "ended"`. |
| `GET /api/im/calls?conversation=` | Your running or ringing calls (a client that reconnects resumes; a group member sees a running call and can join it). |
| `GET /api/im/calls/{id}` | One call. |
| `POST /api/im/calls/{id}/ringing` | The callee's device rings. |
| `POST /api/im/calls/{id}/accept` | `{"sid"}`. Take the call or join a running group call. Returns the call with `participants`: offer to each. |
| `POST /api/im/calls/{id}/reject` | Decline. |
| `POST /api/im/calls/{id}/end` | Hang up; the caller cancels a call that still rings. A call between two ends for both, a group call ends when fewer than two are left. |
| `POST /api/im/calls/{id}/invite` | `{"users": [...]}`. A participant rings more group members during the call. |
| `POST /api/im/calls/{id}/signal` | `{"to": "<user id>", "data": {...}}`. Relays an SDP offer / answer or an ICE candidate (JSON, 16KB at most) to a participant. The server does not read it. |
| `GET /api/im/calls/{id}/sfu` | Calls in `sfu` mode: `{url, token, room}` for the LiveKit client SDK. |

MCP: the tool `im_call` (`config`, `start`, `accept`, `reject`, `end`, `invite`, `status`, `active`, `sfu`) controls calls.
It cannot carry media: an agent that wants to speak and listen runs a WebRTC stack (see below).

## Group calls: mesh or SFU

* A group (or a call) of up to **4** people (`CALLS_MESH_MAX`) is a **mesh**: nothing to run, every pair negotiates
  its own connection through `signal`. A 4 person video call uploads three streams per participant: fine on a desktop,
  heavy on a phone.
* A group above that needs an **SFU**. Run [LiveKit](https://docs.livekit.io/home/self-hosting/) and set `LIVEKIT_URL`,
  `LIVEKIT_API_KEY`, `LIVEKIT_API_SECRET`: calls of bigger groups start with `mode: "sfu"`, ringing, accepting, declining
  and the call record work the same, and each participant calls `GET /api/im/calls/{id}/sfu` and joins the room with the
  LiveKit client SDK (the room is the call id, the identity is the user id). Without LiveKit the start is refused with
  "Group calls are limited to N members on this server."
* During a call `invite` rings members that were busy, declined, or joined the group later; their invitation expires
  after the ring time.

## Servers: STUN and TURN

About one call in five needs a relay (symmetric NATs, corporate firewalls), so run a TURN server.

* **Embedded** (simplest): `CALLS_TURN_LISTEN=:3478` and `CALLS_TURN_PUBLIC_IP=<the public IP of the server>`. The Pion TURN
  server starts with the application and authenticates the temporary credentials of `/api/im/calls/config`. Open the UDP
  port 3478 and the relay port range `CALLS_TURN_MIN_PORT`-`CALLS_TURN_MAX_PORT` (default 49152-49999) in the firewall.
  By default it refuses to relay to loopback and private addresses (`CALLS_TURN_ALLOW_PRIVATE=true` only for tests), so
  a user can not use it to reach your internal network, and one credential has at most 8 allocations.
  `CALLS_TURN_SECRET` pins the shared secret (otherwise a random one is used, valid for this process: set it when you
  run several nodes).
  **In Docker use the host network** (`network_mode: host`) for the embedded server: with published ports (and the
  Docker proxy, one process per port of the relay range) the media between two relayed users loops back with a rewritten
  source address, the permission check drops it and a call that needs the relay has no media. Otherwise use coturn.
* **External coturn**: `CALLS_TURN_URLS=turn:turn.example.com:3478?transport=udp,turns:turn.example.com:5349` and
  `CALLS_TURN_SECRET=<static-auth-secret>` with `use-auth-secret` in `turnserver.conf`. Use `turns:` (TLS on 443) to
  pass restrictive firewalls. In Docker run coturn on the host network, with `--use-auth-secret`,
  `--static-auth-secret=<CALLS_TURN_SECRET>`, `--min-port`/`--max-port` (a small range, open it in the firewall),
  `--no-tcp-relay` and `--denied-peer-ip` for the loopback, private and link-local ranges. Check it with
  `examples/im/calls/simulate.sh <base>` and `RELAY=1`, which forces all the media through the relay.
* **STUN**: `CALLS_STUN_URLS` (default `stun:stun.l.google.com:19302`; `off` to use none, eg. on a private network).

## Environment variables

| Variable | Default | |
|---|---|---|
| `CALLS_AUDIO_ENABLED` | `false` | Voice calls. While off, starting one is refused (403). |
| `CALLS_VIDEO_ENABLED` | `false` | Video calls. While off, starting one is refused and no video (camera or screen) can be negotiated in a voice call. |
| `CALLS_RING_SECONDS` | `45` | How long a call rings before it is missed. |
| `CALLS_MAX_MINUTES` | `240` | Hard limit of a call. |
| `CALLS_GRACE_SECONDS` | `20` | A participant without any connection for that long is dropped (`left`, `disconnected`). |
| `CALLS_MESH_MAX` | `4` | Largest peer to peer call. |
| `CALLS_START_PER_MINUTE` | `10` | Calls a user can start per minute. |
| `CALLS_STUN_URLS` | Google STUN | Comma separated `stun:` URLs, `off` for none. |
| `CALLS_TURN_LISTEN` | off | Starts the embedded TURN server on this UDP address, eg. `:3478`. |
| `CALLS_TURN_PUBLIC_IP` | | Public IP of the embedded TURN server (required with `CALLS_TURN_LISTEN`). |
| `CALLS_TURN_MIN_PORT`, `CALLS_TURN_MAX_PORT` | `49152`, `49999` | Relay port range. |
| `CALLS_TURN_ALLOW_PRIVATE` | `false` | Allow relaying to private addresses (tests only). |
| `CALLS_TURN_URLS` | the embedded server | `turn:` / `turns:` URLs of an external TURN server. |
| `CALLS_TURN_SECRET` | random | Shared secret of the temporary credentials. |
| `CALLS_TURN_TTL_SECONDS` | `21600` | Validity of the credentials. |
| `LIVEKIT_URL`, `LIVEKIT_API_KEY`, `LIVEKIT_API_SECRET` | off | LiveKit server for calls above the mesh size. |

## Client rules (weak networks)

1. Get `GET /api/im/calls/config` when a call starts or rings, not at login (the TURN credentials expire).
2. Ring the callee screen on `incoming` and answer `ringing`; stop on `handled`, `ended` or after `ringSeconds`.
3. On a websocket reconnect during a call you get `resume`: `accept` again with your `sid` and re-offer (ICE restart).
   A participant that stays disconnected longer than `CALLS_GRACE_SECONDS` is dropped from the call.
4. Queue the ICE candidates that arrive before the remote description is set (the example clients do).
5. Signaling messages are small and idempotent; a lost one makes the connection fail, in which case hang up and call again.
6. Show the call record from the conversation history: `kind: "system"` with `metadata.event == "call"` (`status`, `media`,
   `duration`).

## Security

* Media is DTLS-SRTP encrypted between the peers (or to the SFU). The SDP carries the DTLS fingerprints and travels
  through this server, so a malicious server could in theory swap them: for calls that must not trust the server, compare
  a short authentication string out of band (the fingerprints, shown like a safety number).
* Only members of the conversation can be called or can join; blocked users can't call each other; the signaling is
  accepted only between participants of the call, rate limited per user and call; and calls are limited per user.
* The TURN credentials are tied to a user, expire (6 hours by default) and the embedded server relays to the public
  internet only.

## An AI agent in a call

An agent is a user (see [im-builder-guide.md](im-builder-guide.md)). To take part in calls it needs a WebRTC stack: Pion
(Go), aiortc (Python), the Rust or Node WebRTC crates, or a LiveKit agent. It listens to the websocket for `incoming`,
accepts, negotiates like any peer and then reads the RTP (Opus) of the other side into a speech recognizer and writes the
synthesized speech back. `examples/im/calls/` is a headless Pion client that does the negotiation and sends and
receives RTP: replace its generated payload with the output of a speech pipeline. The MCP tool `im_call` lets an agent
ring people and end calls without any media stack.

## Examples and tests

* `examples/im/calls/simulate.sh <base> [v1.mp4 v2.mp4 v3.mp4 v4.mp4]`: with four video files the AIs use a clip of each (its sound as
  the voice, its picture as the face) instead of the synthetic tone and colour; the analysis then compares every recording
  with the clip that was sent (waveform correlation, frame by frame). `CLIP_START`, `CLIP_SECONDS` and `KEEP=1` tune it.
* The same script with synthetic media: four AIs (alice, bob, carol, dave) hold a 1:1 voice call, a 1:1 video call, a 4 person voice
  call and a 3 person video call. Each AI plays a real Opus recording (a tone of its own frequency) and a real VP8 video (a
  colour of its own) and records what it receives from every other AI; `analyze.py` decodes the recordings and checks that
  each AI hears the right frequency and sees the right colour of each other AI. Needs ffmpeg, Python with numpy and a
  server set up as below.

* `examples/im/bosbase-call.js` and `examples/im/web/index.html`: calls in the browser (buttons in the conversation header, the
  ring screen, tiles for the participants, mute, camera). Without a microphone or camera it sends a synthetic tone and
  picture, so it also works in a headless browser.
* `examples/im/calls/`: the Pion client and the end to end test of the feature: `go run . -base http://127.0.0.1:8099`
  (also `-relay` to force the TURN relay, and `-only sfu` against a server with `LIVEKIT_*`). It needs the users
  alice, bob, carol, dave and erin@example.com (password `Passw0rd!234`) and a server started with
  `CALLS_AUDIO_ENABLED=true CALLS_VIDEO_ENABLED=true CALLS_RING_SECONDS=5 CALLS_GRACE_SECONDS=3 CALLS_TURN_LISTEN=127.0.0.1:3478 CALLS_TURN_PUBLIC_IP=127.0.0.1
  CALLS_TURN_ALLOW_PRIVATE=true`.
