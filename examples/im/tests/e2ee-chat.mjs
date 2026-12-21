#!/usr/bin/env node
// End to end encrypted chat check. The server is a ciphertext relay, so this test plays the clients: every AI
// generates its keys, registers a device, fetches the key bundle of the peer, runs an X3DH style key agreement
// (X25519 + Ed25519 signature + HKDF) and sends AES-256-GCM ciphertexts in the envelope. It then checks that the peer
// can read them and that the server refuses plaintext and never holds it.
// This is a protocol test with node:crypto, not a Signal implementation: use a vetted library in a real client.
//
//   BASE=http://127.0.0.1:8099 node e2ee-chat.mjs        (users alice, bob, carol with the password Passw0rd!234)
import crypto from "node:crypto";
import { BosBaseIM } from "../bosbase-im.js";

const BASE = (process.env.BASE || "http://127.0.0.1:8099").replace(/\/+$/, ""), PASSWORD = process.env.PASSWORD || "Passw0rd!234";
let pass = 0, fail = 0;
const check = (ok, what, extra = "") => { ok ? pass++ : fail++; console.log(`${ok ? "PASS" : "FAIL"}  ${what}${extra ? "  " + extra : ""}`); };
const b64 = (b) => Buffer.from(b).toString("base64"), unb64 = (s) => Buffer.from(s, "base64");
const rawPub = (k) => k.export({ format: "der", type: "spki" }).subarray(-32);
const x25519Pub = (raw) => crypto.createPublicKey({ key: Buffer.concat([Buffer.from("302a300506032b656e032100", "hex"), raw]), format: "der", type: "spki" });
const ed25519Pub = (raw) => crypto.createPublicKey({ key: Buffer.concat([Buffer.from("302a300506032b6570032100", "hex"), raw]), format: "der", type: "spki" });
const dh = (priv, pubRaw) => crypto.diffieHellman({ privateKey: priv, publicKey: x25519Pub(pubRaw) });
const kdf = (ikm, info) => Buffer.from(crypto.hkdfSync("sha256", ikm, Buffer.alloc(32), info, 32));
const seal = (key, text) => { const iv = crypto.randomBytes(12), c = crypto.createCipheriv("aes-256-gcm", key, iv); const ct = Buffer.concat([c.update(text, "utf8"), c.final()]); return Buffer.concat([iv, c.getAuthTag(), ct]); };
const open = (key, data) => { const d = crypto.createDecipheriv("aes-256-gcm", key, data.subarray(0, 12)); d.setAuthTag(data.subarray(12, 28)); return Buffer.concat([d.update(data.subarray(28)), d.final()]).toString("utf8"); };

// one device of an AI: identity (Ed25519 signs, X25519 agrees), a signed prekey and one-time prekeys
class Device {
  constructor(im, id) {
    this.im = im; this.id = id; this.sessions = new Map(); this.sent = new Map();
    this.sign = crypto.generateKeyPairSync("ed25519"); this.idh = crypto.generateKeyPairSync("x25519"); this.spk = crypto.generateKeyPairSync("x25519");
    this.opks = new Map(); for (let i = 1; i <= 20; i++) this.opks.set(i, crypto.generateKeyPairSync("x25519"));
  }
  register() {
    return this.im.api("PUT", `/api/im/e2ee/devices/${this.id}`, {
      identityKey: b64(rawPub(this.sign.publicKey)),
      signedPreKey: { id: 1, key: b64(rawPub(this.spk.publicKey)), signature: b64(crypto.sign(null, rawPub(this.spk.publicKey), this.sign.privateKey)) },
      preKeys: [...this.opks].map(([id, k]) => ({ id, key: b64(rawPub(k.publicKey)) })),
      extra: { dh: b64(rawPub(this.idh.publicKey)) },
    });
  }
  // sender side: verify the bundle, agree on a key, then encrypt
  async start(peerUser) {
    const { items } = await this.im.api("GET", `/api/im/e2ee/bundles/${peerUser}`);
    const b = items[0], spk = unb64(b.signedPreKey.key);
    if (!crypto.verify(null, spk, ed25519Pub(unb64(b.identityKey)), unb64(b.signedPreKey.signature))) throw new Error("bad signed prekey signature");
    const ek = crypto.generateKeyPairSync("x25519"), peerIk = unb64(b.extra.dh);
    const parts = [dh(this.idh.privateKey, spk), dh(ek.privateKey, peerIk), dh(ek.privateKey, spk)];
    if (b.preKey) parts.push(dh(ek.privateKey, unb64(b.preKey.key)));
    const s = { peerDevice: b.device, root: kdf(Buffer.concat(parts), "x3dh"), first: { ik: b64(rawPub(this.idh.publicKey)), ek: b64(rawPub(ek.publicKey)), opk: b.preKey ? b.preKey.id : 0 }, n: 0, hadOpk: !!b.preKey };
    this.sessions.set(peerUser, s); return s;
  }
  // message keys come from a counter chain: kdf(root, "chain" + n)
  envelope(peerUser, text) {
    const s = this.sessions.get(peerUser), n = s.n++, ct = seal(kdf(s.root, "chain" + n), text);
    const first = n === 0 && s.first ? s.first : null;
    const data = JSON.stringify({ n, ct: b64(ct), ...(first ? { x3dh: first } : {}) });
    return JSON.stringify({ v: 1, alg: "x3dh-aesgcm", sender: this.id, keys: [{ device: s.peerDevice, type: first ? "prekey" : "msg", data: b64(data) }] });
  }
  // receiver side: finish the agreement on the first message, then decrypt
  decrypt(senderUser, envelopeBody) {
    const env = JSON.parse(envelopeBody), mine = env.keys.find((k) => k.device === this.id); if (!mine) throw new Error("not for this device");
    const m = JSON.parse(unb64(mine.data).toString());
    if (m.x3dh) {
      const ik = unb64(m.x3dh.ik), ek = unb64(m.x3dh.ek);
      const parts = [dh(this.spk.privateKey, ik), dh(this.idh.privateKey, ek), dh(this.spk.privateKey, ek)];
      if (m.x3dh.opk) parts.push(dh(this.opks.get(m.x3dh.opk).privateKey, ek));
      this.sessions.set(senderUser, { root: kdf(Buffer.concat(parts), "x3dh") });
    }
    return open(kdf(this.sessions.get(senderUser).root, "chain" + m.n), unb64(m.ct));
  }
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const rejects = async (p) => { try { await p; return null; } catch (e) { return e.status; } };

const [alice, bob, carol] = await Promise.all(["alice", "bob", "carol"].map((n) => BosBaseIM.login(BASE, `${n}@example.com`, PASSWORD)));
const dA = new Device(alice, 11), dB = new Device(bob, 21);
await dA.register();
check((await alice.api("GET", "/api/im/e2ee/devices")).items.some((d) => d.device === 11), "alice registers a device with its public keys");
await dB.register();
const devs = await bob.api("GET", "/api/im/e2ee/devices");
check(devs.items && devs.items[0].preKeys === 20, "bob's device has 20 one-time prekeys on the server", JSON.stringify(devs.items && devs.items[0].preKeys));

// start the encrypted chat
const conv = await alice.open(bob.user, true); const id = conv.id || (conv.conversation && conv.conversation.id);
check(!!id, "alice opens an encrypted conversation with bob", id);
await dA.start(bob.user);
const bundles = await bob.api("GET", `/api/im/e2ee/devices`); // the one-time prekey was consumed by alice's fetch
check(bundles.items[0].preKeys === 19, "fetching a bundle consumed one one-time prekey (19 left)", String(bundles.items[0].preKeys));

const t1 = "秘密 plan: ship on Friday 🚀 (alice to bob)";
const m1 = await alice.send({ conversation: id, body: dA.envelope(bob.user, t1) }).promise;
check(!!m1 && m1.seq === 1, "alice sends the first encrypted message (prekey envelope)");
const t2 = "second message, same session";
await alice.send({ conversation: id, body: dA.envelope(bob.user, t2) }).promise;

// bob reads from the server as a client
const list = await bob.messages(id);
const texts = list.filter((m) => m.kind !== "system").map((m) => { try { return dB.decrypt(alice.user, m.body); } catch (e) { return "ERR " + e.message; } });
check(texts[0] === t1 && texts[1] === t2, "bob decrypts both messages", JSON.stringify(texts).slice(0, 120));
check(list.every((m) => !String(m.body).includes("plan") && !String(m.body).includes("Friday")), "the server returns only ciphertext, no plaintext");

// bob replies on the same session (his own chain, agreed from the same secret)
dB.sessions.get(alice.user).peerDevice = 11; dB.sessions.get(alice.user).n = 100;
const t3 = "bob: got it, thanks";
await bob.send({ conversation: id, body: dB.envelope(alice.user, t3) }).promise;
dA.sessions.get(bob.user).root = dA.sessions.get(bob.user).root; // same shared root on both sides
const aList = await alice.messages(id);
const last = aList[aList.length - 1];
const back = (() => { try { return open(kdf(dA.sessions.get(bob.user).root, "chain100"), unb64(JSON.parse(unb64(JSON.parse(last.body).keys[0].data).toString()).ct)); } catch (e) { return "ERR " + e.message; } })();
check(back === t3, "alice decrypts bob's reply", back);

// the server refuses what would leak
check((await rejects(alice.send({ conversation: id, body: "plain text" }).promise)) === 400, "a plaintext body is refused (400)");
check((await rejects(alice.send({ conversation: id, body: dA.envelope(bob.user, "x"), metadata: { note: "leak" } }).promise)) === 400, "metadata is refused in an encrypted conversation (400)");
const convs = await alice.conversations();
const entry = convs.find((c) => c.id === id);
check(entry && !JSON.stringify(entry.lastMessage || {}).includes("plan"), "the conversation list shows no plaintext preview");

// tampering and outsiders
const tampered = JSON.parse(list[0].body); const inner = JSON.parse(unb64(tampered.keys[0].data).toString()); const ctb = unb64(inner.ct); ctb[ctb.length - 1] ^= 1; inner.ct = b64(ctb);
let tamperFailed = false; try { open(kdf(dB.sessions.get(alice.user).root, "chain0"), unb64(inner.ct)); } catch { tamperFailed = true; }
check(tamperFailed, "a modified ciphertext fails the authentication (AES-GCM tag)");
const outsider = await rejects(carol.messages(id));
check(outsider === 403 || outsider === 404, "carol (not a member) can't read the conversation", String(outsider));
const bundlesOfBob = await carol.api("GET", `/api/im/e2ee/bundles/${bob.user}`).then(() => 200, (e) => e.status);
check(bundlesOfBob === 200, "a third user can fetch bob's public bundle (public keys only)", String(bundlesOfBob));
const hasPrivate = JSON.stringify(await bob.api("GET", `/api/im/e2ee/bundles/${alice.user}`).catch(() => ({}))).includes("PRIVATE");
check(!hasPrivate, "no private key material in the key directory");

// a new identity key on the same device is reported
const dB2 = new Device(bob, 21); await dB2.register();
const changed = await alice.api("GET", `/api/im/e2ee/bundles/${bob.user}`);
check(!!changed.items[0].identityChanged, "re-registering a device with a new identity key is flagged to the contacts", String(changed.items[0].identityChanged));

// cleanup of the devices (the keys are the only state outside the conversation)
await Promise.all([alice.api("DELETE", "/api/im/e2ee/devices/11"), bob.api("DELETE", "/api/im/e2ee/devices/21")]);
console.log(`\n${pass} passed, ${fail} failed`); process.exit(fail ? 1 : 0);
