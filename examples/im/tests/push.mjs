#!/usr/bin/env node
// Offline push check: a user that is not connected gets a notification at the devices it registered.
// A webhook (json and text, ntfy style) and a Web Push subscription are served by this script: the Web Push body is
// decrypted here (RFC 8291) like a browser would, and the VAPID signature header is checked.
//
// The server must be able to send to this machine: start it with IM_PUSH_ALLOW_PRIVATE=true (a test on localhost).
//
//   BASE=http://127.0.0.1:8099 PASSWORD=... node push.mjs        (users alice, bob, carol, dave@example.com)
import crypto from "node:crypto";
import http from "node:http";
import { BosBaseIM } from "../bosbase-im.js";

const BASE = (process.env.BASE || "http://127.0.0.1:8099").replace(/\/+$/, ""), PASSWORD = process.env.PASSWORD || "Passw0rd!234";
let pass = 0, fail = 0;
const check = (ok, what, extra = "") => { ok ? pass++ : fail++; console.log(`${ok ? "PASS" : "FAIL"}  ${what}${extra ? "  " + extra : ""}`); };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const status = async (p) => { try { await p; return 200; } catch (e) { return e.status || 0; } };
const b64u = (b) => Buffer.from(b).toString("base64url");
const run = Math.random().toString(36).slice(2, 8);

// ---- the receiving side: a webhook and a Web Push endpoint ----
const hooks = []; let webpushStatus = 201;
const ua = crypto.createECDH("prime256v1"); ua.generateKeys(); const authSecret = crypto.randomBytes(16);
function decryptWebPush(body) { // RFC 8291 aes128gcm
  const salt = body.subarray(0, 16), idlen = body[20], asPub = body.subarray(21, 21 + idlen), data = body.subarray(21 + idlen);
  const ecdh = ua.computeSecret(asPub), uaPub = ua.getPublicKey();
  const ikm = Buffer.from(crypto.hkdfSync("sha256", ecdh, authSecret, Buffer.concat([Buffer.from("WebPush: info\0"), uaPub, asPub]), 32));
  const cek = Buffer.from(crypto.hkdfSync("sha256", ikm, salt, Buffer.from("Content-Encoding: aes128gcm\0"), 16));
  const nonce = Buffer.from(crypto.hkdfSync("sha256", ikm, salt, Buffer.from("Content-Encoding: nonce\0"), 12));
  const d = crypto.createDecipheriv("aes-128-gcm", cek, nonce); d.setAuthTag(data.subarray(data.length - 16));
  const plain = Buffer.concat([d.update(data.subarray(0, data.length - 16)), d.final()]);
  return plain.subarray(0, plain.lastIndexOf(2)).toString("utf8");
}
const srv = http.createServer((req, res) => {
  const chunks = []; req.on("data", (c) => chunks.push(c)); req.on("end", () => {
    const body = Buffer.concat(chunks); const rec = { path: req.url, headers: req.headers, at: Date.now() };
    if (req.url.startsWith("/webpush")) { try { rec.json = JSON.parse(decryptWebPush(body)); } catch (e) { rec.error = e.message; } hooks.push(rec); res.statusCode = webpushStatus; }
    else { rec.text = body.toString(); try { rec.json = JSON.parse(rec.text); } catch {} hooks.push(rec); res.statusCode = 200; }
    res.end();
  });
}).listen(0, "127.0.0.1");
await new Promise((r) => srv.on("listening", r)); const port = srv.address().port; const HOOK = `http://127.0.0.1:${port}`;
const waitHook = async (pred, ms = 6000) => { const t = Date.now(); for (;;) { const h = hooks.find(pred); if (h) return h; if (Date.now() - t > ms) return null; await sleep(25); } };

const login = (n) => BosBaseIM.login(BASE, `${n}@example.com`, PASSWORD);
const alice = await login("alice"), bob = await login("bob"), carol = await login("carol"), dave = await login("dave");
// alice and carol are connected, bob (and dave) are not
for (const im of [alice, carol]) { im.connect(); await new Promise((r) => im.on("synced", r)); }

// ---- registration ----
const cfg = await bob.api("GET", "/api/im/push/config");
check(cfg.enabled && cfg.vapidPublicKey && cfg.vapidPublicKey.length > 60 && cfg.kinds.includes("webpush"), "the server publishes its VAPID public key", cfg.vapidPublicKey && cfg.vapidPublicKey.slice(0, 12));
check((await bob.api("GET", "/api/im/push/config")).vapidPublicKey === cfg.vapidPublicKey, "and keeps the same key");
for (const d of (await bob.api("GET", "/api/im/push/devices")).items) await bob.api("DELETE", `/api/im/push/devices/${d.id}`);
const dJson = await bob.api("PUT", "/api/im/push/devices", { kind: "webhook", endpoint: `${HOOK}/json-${run}`, secret: "s3cret", label: "bot" });
const dText = await bob.api("PUT", "/api/im/push/devices", { kind: "webhook", endpoint: `${HOOK}/text-${run}`, format: "text", label: "ntfy" });
const dWeb = await bob.api("PUT", "/api/im/push/devices", { kind: "webpush", endpoint: `${HOOK}/webpush-${run}`, keys: { p256dh: b64u(ua.getPublicKey()), auth: b64u(authSecret) }, label: "browser" });
check(dJson.id && dText.id && dWeb.id && dJson.kind === "webhook" && dWeb.kind === "webpush", "bob registers a json webhook, a text webhook and a Web Push subscription");
check(!JSON.stringify(dJson).includes("s3cret") && !JSON.stringify(await bob.api("GET", "/api/im/push/devices")).includes("s3cret"), "the secrets are never returned");
check((await bob.api("PUT", "/api/im/push/devices", { kind: "webhook", endpoint: `${HOOK}/json-${run}`, secret: "s3cret", label: "bot2" })).id === dJson.id, "registering the same endpoint again updates it");
check(await status(bob.api("PUT", "/api/im/push/devices", { kind: "webpush", endpoint: `${HOOK}/x`, keys: { p256dh: "AAAA", auth: "AAAA" } })) === 400, "a Web Push device with bad keys is refused (400)");
check(await status(bob.api("PUT", "/api/im/push/devices", { kind: "webhook", endpoint: "ftp://example.com/x" })) === 400, "a URL that is not https is refused (400)");
check(await status(carol.api("DELETE", `/api/im/push/devices/${dJson.id}`)) === 404, "another user can't remove the device (404)");

// ---- a message for an offline user ----
const t0 = Date.now();
const m1 = await alice.send({ peer: "bob@example.com", body: `hello bob ${run}` }).promise;
const hj = await waitHook((h) => h.path === `/json-${run}`), ht = await waitHook((h) => h.path === `/text-${run}`), hw = await waitHook((h) => h.path === `/webpush-${run}`);
check(!!hj && hj.json.type === "message" && hj.json.title === "alice" && hj.json.body === `hello bob ${run}` && hj.json.conversation === m1.conversation && hj.json.message === m1.id, "a json webhook gets the notification", hj && `${hj.at - t0} ms`);
check(hj && hj.headers.authorization === "Bearer s3cret" && hj.headers["x-bosbase-event"] === "message", "with its secret as a Bearer token");
check(!!ht && ht.text === `hello bob ${run}` && decodeURIComponent(ht.headers.title) === "alice", "a text webhook (ntfy style) gets the text and the Title header");
check(!!hw && !hw.error && hw.json.body === `hello bob ${run}` && hw.json.sender === alice.user, "a Web Push endpoint gets the message encrypted: it decrypts with the subscription keys", hw && (hw.error || ""));
check(!!hw && /^vapid t=.+, k=.+$/.test(hw.headers.authorization || "") && hw.headers.ttl === "86400" && hw.headers["content-encoding"] === "aes128gcm", "signed with VAPID, aes128gcm, TTL one day");
const vk = hw && /k=([^,\s]+)/.exec(hw.headers.authorization)[1];
check(vk === cfg.vapidPublicKey, "the VAPID key of the request is the published one");

// ---- coalescing, own messages, online users ----
const before = hooks.filter((h) => h.path === `/json-${run}`).length;
for (let i = 0; i < 3; i++) await alice.send({ peer: "bob@example.com", body: `burst ${i}` }).promise;
await sleep(800);
check(hooks.filter((h) => h.path === `/json-${run}`).length === before, "a burst in the same conversation is coalesced: no second notification within a few seconds");
await sleep(4200);
await alice.send({ peer: "bob@example.com", body: "later" }).promise;
check(!!(await waitHook((h) => h.path === `/json-${run}` && h.json && h.json.body === "later")), "the next notification comes after the window, with the latest message");
const n = hooks.length;
await bob.api("POST", "/api/im/send", { peer: "alice@example.com", body: "my own message", clientId: `own-${run}` });
await sleep(600);
check(hooks.length === n, "the sender is not notified of their own message");
await carol.api("PUT", "/api/im/push/devices", { kind: "webhook", endpoint: `${HOOK}/carol-${run}` });
await alice.send({ peer: "carol@example.com", body: "carol is online" }).promise; await sleep(800);
check(!hooks.some((h) => h.path === `/carol-${run}`), "a user who is connected gets no push (the websocket has the message)");

// ---- preview off, mute, encrypted, media, group, channel ----
const conv2 = (await alice.api("POST", "/api/im/conversations", { peer: "dave@example.com" })).id;
await dave.api("PUT", "/api/im/push/devices", { kind: "webhook", endpoint: `${HOOK}/dave-${run}`, preview: false });
await alice.send({ conversation: conv2, body: "a secret plan" }).promise;
const hd = await waitHook((h) => h.path === `/dave-${run}`);
check(!!hd && hd.json.body === "New message" && !JSON.stringify(hd.json).includes("secret"), "a device that asked for no preview gets no text");
await dave.api("PATCH", `/api/im/conversations/${conv2}`, { muted: true });
await sleep(4300); const nd = hooks.filter((h) => h.path === `/dave-${run}`).length;
await alice.send({ conversation: conv2, body: "muted message" }).promise; await sleep(700);
check(hooks.filter((h) => h.path === `/dave-${run}`).length === nd, "a muted conversation sends no push");
await dave.api("PATCH", `/api/im/conversations/${conv2}`, { muted: false });
await alice.send({ conversation: conv2, body: "", metadata: { attachments: [{ type: "image", url: "https://example.com/a.png", name: "a.png", mime: "image/png", size: 1 }] } }).promise;
check(!!(await waitHook((h) => h.path === `/dave-${run}` && h.at > Date.now() - 3000 && h.json.body === "New message")), "(preview off) a photo is announced without detail");
await bob.api("PATCH", `/api/im/push/devices`, {}).catch(() => {});
await alice.send({ peer: "bob@example.com", body: "", metadata: { sticker: { id: "wave", set: "x" } } }).promise;
await sleep(4300);
await alice.send({ peer: "bob@example.com", body: "", metadata: { attachments: [{ type: "video", url: "https://example.com/a.mp4", name: "a.mp4", mime: "video/mp4", size: 1 }] } }).promise;
check(!!(await waitHook((h) => h.path === `/json-${run}` && h.json.body === "Video")), "a video without a caption shows the word Video");

const grp = await alice.api("POST", "/api/im/groups", { name: `Team ${run}`, members: ["bob@example.com"] });
await sleep(4300);
await alice.send({ conversation: grp.id, body: "standup now" }).promise;
const hg = await waitHook((h) => h.path === `/json-${run}` && h.json.conversation === grp.id);
check(!!hg && hg.json.title === `Team ${run}` && hg.json.body === "alice: standup now", "a group notification has the group name and the sender");

const ch = await alice.api("POST", "/api/im/channels", { name: "Pushed channel", slug: `pushed-${run}` });
await bob.api("POST", `/api/im/channels/${ch.slug}/subscribe`, {});
await alice.api("POST", `/api/im/channels/${ch.slug}/publish`, { body: `channel post ${run}` });
const hc = await waitHook((h) => h.path === `/json-${run}` && h.json.conversation === ch.id);
check(!!hc && hc.json.title === "Pushed channel" && hc.json.body === `channel post ${run}`, "an offline subscriber of a channel gets the post");
await bob.api("PATCH", `/api/im/conversations/${ch.id}`, { muted: true });
await alice.api("DELETE", `/api/im/channels/${ch.slug}`);

// ---- encrypted conversations never leak ----
const bobDevices = (await bob.api("GET", "/api/im/e2ee/devices")).items;
const enc = await alice.api("POST", "/api/im/conversations", { peer: "bob@example.com", encrypted: true });
const env = JSON.stringify({ v: 1, sender: 1, keys: [{ device: 1, type: "msg", data: Buffer.from("ciphertext-" + run).toString("base64") }] });
await alice.send({ conversation: enc.id, body: env }).promise;
const he = await waitHook((h) => h.path === `/json-${run}` && h.json.conversation === enc.id);
check(!!he && he.json.body === "New encrypted message" && !JSON.stringify(he.json).includes("ciphertext"), "an end to end encrypted conversation notifies without any content");

// ---- calls ----
await sleep(4300);
const call = await alice.api("POST", "/api/im/calls", { peer: "bob@example.com", media: "video" });
const hcall = await waitHook((h) => h.path === `/json-${run}` && h.json.type === "call");
check(!!hcall && hcall.json.call === call.id && hcall.json.media === "video" && hcall.json.urgent && hcall.json.title === "Incoming video call" && hcall.json.body === "alice", "an incoming call to an offline user is pushed as urgent");
const hcw = await waitHook((h) => h.path === `/webpush-${run}` && h.json && h.json.type === "call");
check(!!hcw && hcw.headers.urgency === "high" && Number(hcw.headers.ttl) <= 120, "the Web Push of a call has the urgency high and a TTL of the ring time", hcw && `ttl ${hcw.headers.ttl}`);
await alice.api("POST", `/api/im/calls/${call.id}/end`, {}).catch(() => {});

// ---- test, gone devices, failures ----
const test = await bob.api("POST", "/api/im/push/test", {});
check(test.items.length === 3 && test.items.every((r) => r.ok), "the test action reaches every device and reports it", JSON.stringify(test.items.map((r) => r.status)));
webpushStatus = 410;
await sleep(100);
const t2 = await bob.api("POST", "/api/im/push/test", {});
check(t2.items.some((r) => r.kind === "webpush" && !r.ok && r.status === 410), "a push service that answers 410 is reported");
await sleep(4300);
await alice.send({ peer: "bob@example.com", body: "after gone" }).promise;
await sleep(1500);
check(!(await bob.api("GET", "/api/im/push/devices")).items.some((d) => d.id === dWeb.id), "a subscription that the push service reports gone (410) is forgotten");
const fn = await bob.api("PUT", "/api/im/push/devices", { kind: "webhook", endpoint: `https://example.invalid/none-${run}`, label: "dead" });
check(fn.id && (await bob.api("POST", "/api/im/push/test", {})).items.some((r) => r.device === fn.id && !r.ok), "an unreachable device is reported and kept (until it fails 10 times)");

// ---- MCP ----
const mcp = async (token, name, args) => { const r = await (await fetch(BASE + "/api/mcp", { method: "POST", headers: { Authorization: token, "Content-Type": "application/json" }, body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: args } }) })).json(); return r.result.isError ? { error: r.result.content[0].text } : JSON.parse(r.result.content[0].text); };
const reg = await mcp(bob.token, "im_push", { action: "register", kind: "webhook", endpoint: `${HOOK}/mcp-${run}`, label: "agent" });
check(reg.id && (await mcp(bob.token, "im_push", { action: "list" })).items.some((d) => d.id === reg.id), "MCP im_push registers and lists a destination");
check((await mcp(bob.token, "im_push", { action: "test" })).items.some((r) => r.device === reg.id && r.ok), "MCP im_push test");
await mcp(bob.token, "im_push", { action: "remove", id: reg.id });
for (const d of (await bob.api("GET", "/api/im/push/devices")).items) await bob.api("DELETE", `/api/im/push/devices/${d.id}`);
for (const u of [carol, dave]) for (const d of (await u.api("GET", "/api/im/push/devices")).items) await u.api("DELETE", `/api/im/push/devices/${d.id}`);
check((await bob.api("GET", "/api/im/push/devices")).items.length === 0, "the devices are removed");

alice.close(); carol.close(); srv.close();
console.log(`\n${pass} passed, ${fail} failed`); process.exit(fail ? 1 : 0);
