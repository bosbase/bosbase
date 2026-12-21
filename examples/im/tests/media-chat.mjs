#!/usr/bin/env node
// Simulates a team of AIs chatting over BosBase IM with text, emoji, stickers, images, video, voice notes and files
// (documents, archives, non-ASCII file names, a large file), then checks that everything arrives intact.
//
//   BASE=http://127.0.0.1:8099 node media-chat.mjs
//
// Needs 4 users alice/bob/carol/dave@example.com with the password Passw0rd!234 (override with PASSWORD), node 22+,
// ffmpeg and ImageMagick (`magick` or `convert`) to generate the media.
import { BosBaseIM } from "../bosbase-im.js";
import fs from "node:fs"; import os from "node:os"; import path from "node:path"; import crypto from "node:crypto";
import { execFileSync } from "node:child_process";

const BASE = (process.env.BASE || "http://127.0.0.1:8099").replace(/\/+$/, ""), PASSWORD = process.env.PASSWORD || "Passw0rd!234";
const D = fs.mkdtempSync(path.join(os.tmpdir(), "im-media-"));
let pass = 0, fail = 0;
const check = (ok, what, extra = "") => { ok ? pass++ : fail++; console.log(`${ok ? "PASS" : "FAIL"}  ${what}${extra ? "  " + extra : ""}`); };
const sha = (b) => crypto.createHash("sha256").update(b).digest("hex");
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const run = (cmd, args) => execFileSync(cmd, args, { stdio: ["ignore", "ignore", "inherit"] });
let im7; try { execFileSync("magick", ["-version"], { stdio: "ignore" }); im7 = "magick"; } catch { im7 = "convert"; }

// ---- generate the media ----
const f = (n) => path.join(D, n);
run(im7, ["-size", "640x360", "gradient:blue-purple", "-gravity", "center", "-pointsize", "40", "-fill", "white", "-annotate", "0", "Design v2", f("design.png")]);
run(im7, ["-size", "256x256", "xc:none", "-fill", "gold", "-draw", "circle 128,128 128,20", "-fill", "black", "-draw", "circle 90,100 90,115", "-draw", "circle 166,100 166,115", f("smile.webp")]);
run(im7, ["-size", "595x842", "xc:white", "-pointsize", "30", "-annotate", "+50+100", "Quarterly report", f("report.pdf")]);
run("ffmpeg", ["-loglevel", "error", "-y", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=15:duration=2", "-f", "lavfi", "-i", "sine=frequency=440:duration=2", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", f("demo.mp4")]);
run("ffmpeg", ["-loglevel", "error", "-y", "-f", "lavfi", "-i", "sine=frequency=880:duration=1.5", "-c:a", "libopus", f("voice.ogg")]);
fs.writeFileSync(f("data.csv"), "id,name,score\n1,Ana,9.5\n2,Bo,8.1\n");
fs.writeFileSync(f("会议纪要.txt"), "周会纪要：发布时间定在周五。\n");
run("zip", ["-qj", f("source.zip"), f("data.csv"), f("会议纪要.txt")]);
fs.writeFileSync(f("big.bin"), crypto.randomBytes(30 * 1024 * 1024));
const MIME = { png: "image/png", webp: "image/webp", pdf: "application/pdf", mp4: "video/mp4", ogg: "audio/ogg", csv: "text/csv", txt: "text/plain", zip: "application/zip", bin: "application/octet-stream" };
const TYPE = { png: "image", webp: "image", mp4: "video", ogg: "audio" };

// ---- an AI is a BosBase user with a persona ----
class AI {
  static async create(name) {
    const im = await BosBaseIM.login(BASE, `${name}@example.com`, PASSWORD); const a = new AI(name, im);
    im.on("message", ({ message: m }) => { if (m.sender !== im.user && m.kind !== "system") a.inbox.push(m); });
    im.connect(); await new Promise((r) => im.on("synced", r)); return a;
  }
  constructor(name, im) { this.name = name; this.im = im; this.inbox = []; this.verified = new Set(); }
  async upload(file) {
    const data = fs.readFileSync(f(file)), ext = file.split(".").pop(), fd = new FormData();
    fd.append("file", new Blob([data], { type: MIME[ext] }), file);
    const r = await fetch(BASE + "/api/storage/objects", { method: "POST", headers: { Authorization: this.im.token }, body: fd });
    const o = await r.json(); if (!r.ok) throw new Error(`upload ${file}: ${JSON.stringify(o)}`);
    return { type: TYPE[ext] || "file", url: o.url, name: file, mime: o.contentType, size: o.size, sha256: sha(data) };
  }
  async sendMedia(conv, file, body = "", extra = {}, replyTo) {
    const att = { ...(await this.upload(file)), ...extra };
    return this.im.send({ conversation: conv, body, replyTo, metadata: { attachments: [att] } }).promise;
  }
  say(conv, body, extra = {}) { return this.im.send({ conversation: conv, body, ...extra }).promise; }
  async wait(pred, ms = 8000) { const t = Date.now(); for (;;) { const m = this.inbox.find(pred); if (m) return m; if (Date.now() - t > ms) return null; await sleep(40); } }
  // download like a recipient app: only the link, no BosBase token; verify the hash
  async download(att) { const r = await fetch(att.url), b = Buffer.from(await r.arrayBuffer()); return r.status === 200 && sha(b) === att.sha256 ? b : null; }
}

const [alice, bob, carol, dave] = await Promise.all(["alice", "bob", "carol", "dave"].map(AI.create));
const team = [alice, bob, carol, dave], names = Object.fromEntries(team.map((a) => [a.im.user, a.name]));
const g = await alice.im.createGroup("product-team", ["bob@example.com", "carol@example.com", "dave@example.com"]);
await Promise.all(team.slice(1).map((a) => a.im.catchUp())); await sleep(500);
console.log(`group ${g.id} with ${team.map((a) => a.name).join(", ")}\n`);

// every message of the script: [sender, file|null, text, extra]
const script = [
  [alice, null, "Morning team 👋 design v2 is ready"],
  [alice, "design.png", "design v2", { width: 640, height: 360 }],
  [alice, "smile.webp", "", { width: 256, height: 256 }],
  [bob, null, "Nice! 🎉 here is the source and the numbers"],
  [bob, "source.zip", "source + data"],
  [bob, "report.pdf", "Q report"],
  [bob, "会议纪要.txt", "纪要（中文文件名）"],
  [carol, "demo.mp4", "demo recording", { width: 320, height: 240, duration: 2 }],
  [carol, "voice.ogg", "voice note", { duration: 1.5 }],
  [dave, "big.bin", "30MB dataset"],
  [dave, null, "😂", { metadata: { sticker: { pack: "classic", id: "laugh" } } }],
];
const sent = [];
for (const [who, file, text, extra] of script) {
  const m = file ? await who.sendMedia(g.id, file, text, extra && !extra.metadata ? extra : {}) : await who.say(g.id, text, extra || {});
  sent.push({ who, file, m });
}
await sleep(800);

// ---- every other member received every message, with the media description intact, and can download the files ----
for (const { who, file, m } of sent) {
  const label = `${who.name} -> ${file || (m.metadata?.sticker ? "sticker" : "text")}`;
  const got = await Promise.all(team.filter((a) => a !== who).map((a) => a.wait((x) => x.id === m.id)));
  check(got.every(Boolean), `${label}: delivered to the 3 other members`);
  if (file) {
    const att = got[0].metadata.attachments[0], t0 = Date.now();
    const dl = await Promise.all(team.filter((a) => a !== who).map((a) => a.download(att)));
    check(dl.every(Boolean) && sha(dl[0]) === sha(fs.readFileSync(f(file))), `${label}: 3 members download it, sha256 identical`, `(${(att.size / 1024).toFixed(0)} KB, ${att.type}, ${Date.now() - t0} ms)`);
  } else if (m.metadata?.sticker) check(got.every((x) => x.metadata.sticker.id === "laugh" && x.body === "😂"), `${label}: sticker + emoji intact`);
  else check(got.every((x) => x.body === m.body), `${label}: text (with emoji) intact`);
}

// ---- the AIs react to each other: replies, reactions, edit, delete ----
const design = sent.find((s) => s.file === "design.png").m;
const reply = await bob.say(g.id, "Love the gradient 😍", { replyTo: design.id });
await carol.im.react(design.id, "👍"); await dave.im.react(design.id, "🔥");
const typo = await dave.say(g.id, "Deploy at 5pm"); await dave.im.edit(typo.id, "Deploy at 6pm");
const oops = await carol.say(g.id, "wrong chat"); await carol.im.retract(oops.id);
await sleep(800);
const hist = await alice.im.messages(g.id, { limit: 100 });
const byId = new Map(hist.map((m) => [m.id, m]));
check(byId.get(reply.id)?.replyTo === design.id, "reply to the image is linked");
check(["👍", "🔥"].every((e) => byId.get(design.id).reactions.some((r) => r.emoji === e)), "reactions 👍 🔥 from two AIs on the image");
check(byId.get(typo.id)?.body === "Deploy at 6pm" && byId.get(typo.id).editedAt, "edited message shows the new text");
check(byId.get(oops.id)?.retracted && byId.get(oops.id).body === "", "deleted message is a tombstone");
check(hist.filter((m) => m.kind === "text" && m.metadata?.attachments).length === sent.filter((s) => s.file).length, "group history keeps all the attachment messages with metadata");
const seqs = hist.map((m) => m.seq); check(seqs.every((s, i) => i === 0 || s > seqs[i - 1]), "history is ordered by seq");

// ---- weak network: dave goes offline, the others keep sending media, dave catches up ----
dave.im.close(); await sleep(300);
const off1 = await alice.sendMedia(g.id, "design.png", "sent while dave is offline");
const off2 = await bob.sendMedia(g.id, "report.pdf", "second one");
dave.im = new BosBaseIM({ baseUrl: BASE, token: dave.im.token, storage: { getItem: () => String(dave.im.cursor), setItem() {} } });
const cursorBefore = (await alice.im.api("GET", "/api/im/sync")).cursor - 3; // dave's last cursor is just before the offline messages
const caught = [];
dave.im.cursor = cursorBefore; dave.im.on("message", ({ message: m, source }) => caught.push([source, m.id]));
dave.im.connect(); await new Promise((r) => dave.im.on("synced", r)); await sleep(300);
check([off1.id, off2.id].every((id) => caught.some(([, x]) => x === id)), "offline member recovers the missed media messages with sync", `(${caught.length} changes)`);
dave.im.close();

// ---- direct chats: a file between two AIs, an outsider sees nothing ----
const dm = await carol.im.open("alice@example.com");
const fileMsg = await carol.sendMedia(dm.id, "data.csv", "the numbers");
const gotDm = await alice.wait((m) => m.id === fileMsg.id); check(!!gotDm && !!(await alice.download(gotDm.metadata.attachments[0])), "1:1: csv file delivered and downloadable");
const r = await fetch(`${BASE}/api/im/conversations/${dm.id}/messages`, { headers: { Authorization: dave.im.token } });
check(r.status === 404, "a non-member can't read the 1:1 conversation", `status ${r.status}`);
const attUrl = gotDm.metadata.attachments[0].url; const unsigned = await fetch(attUrl.split("?")[0]);
check([401, 403].includes(unsigned.status), "the file link without its signature is refused", `status ${unsigned.status}`);

// ---- range request on the video, conversation previews ----
const vid = sent.find((s) => s.file === "demo.mp4").m.metadata.attachments[0];
check((await fetch(vid.url, { headers: { Range: "bytes=0-99" } })).status === 206, "video supports Range (streaming / seeking)");
const list = await alice.im.conversations(); const c = list.find((x) => x.id === dm.id);
check(c.lastMessage.media === "file", "conversation preview says media=file", `(${c.lastMessage.media})`);

console.log(`\n${pass} passed, ${fail} failed`);
fs.rmSync(D, { recursive: true, force: true }); process.exit(fail ? 1 : 0);
