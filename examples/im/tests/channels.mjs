#!/usr/bin/env node
// Publish / subscribe check of the channels of the BosBase instant messaging service: public and private channels,
// user feeds (follow), publishers and subscribers, media posts, offline catch-up, a fan-out to many subscribers.
//
//   BASE=http://127.0.0.1:8099 PASSWORD=... node channels.mjs
//   ADMIN_EMAIL=... ADMIN_PASSWORD=... FAN=60   (optional: creates FAN temporary users for the fan-out test, then deletes them)
//
// Needs the users alice, bob, carol, dave@example.com (password PASSWORD, default Passw0rd!234).
import { BosBaseIM } from "../bosbase-im.js";

const BASE = (process.env.BASE || "http://127.0.0.1:8099").replace(/\/+$/, ""), PASSWORD = process.env.PASSWORD || "Passw0rd!234";
const FAN = Number(process.env.FAN || 60);
let pass = 0, fail = 0;
const check = (ok, what, extra = "") => { ok ? pass++ : fail++; console.log(`${ok ? "PASS" : "FAIL"}  ${what}${extra ? "  " + extra : ""}`); };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const status = async (p) => { try { await p; return 200; } catch (e) { return e.status || 0; } };
const run = Math.random().toString(36).slice(2, 8);

class Client {
  static async create(name, identity = `${name}@example.com`, password = PASSWORD) {
    const im = await BosBaseIM.login(BASE, identity, password); const c = new Client(name, im);
    im.on("message", ({ message: m }) => { if (m.kind !== "system") c.inbox.push(m); });
    im.on("conversation", (e) => c.events.push(e));
    im.connect(); await new Promise((r) => im.on("synced", r)); return c;
  }
  constructor(name, im) { this.name = name; this.im = im; this.inbox = []; this.events = []; }
  async wait(pred, ms = 8000) { const t = Date.now(); for (;;) { const m = this.inbox.find(pred); if (m) return m; if (Date.now() - t > ms) return null; await sleep(25); } }
  got(conv) { return this.inbox.filter((m) => m.conversation === conv); }
}

const [alice, bob, carol, dave] = await Promise.all(["alice", "bob", "carol", "dave"].map((n) => Client.create(n)));
const slug = `news-${run}`;

// ---- a public channel ----
const ch = await alice.im.createChannel({ name: "Release news", slug, description: "What ships, when #" + run });
check(ch.kind === "channel" && ch.channel && ch.public && ch.slug === slug && ch.myRole === "owner", "alice creates a public channel", `${ch.kind} ${ch.slug}`);
const found = await bob.im.discoverChannels({ q: run });
check(found.length === 1 && found[0].id === ch.id && !found[0].subscribed && found[0].subscribers === 1, "bob finds it by a word of its description", JSON.stringify(found.map((c) => c.slug)));
check((await bob.im.channelInfo(slug)).id === ch.id, "a channel is addressed by its slug as well as by its id");
await bob.im.subscribe(slug); await carol.im.subscribe(ch.id);
check((await bob.im.subscribe(slug)).id === ch.id, "subscribing twice is harmless");
check((await bob.im.discoverChannels({ q: run }))[0].subscribers === 3, "the channel has 3 members (the owner and 2 subscribers)");

// ---- publish and receive ----
const p1 = await alice.im.publish(slug, { body: `Version 1 is out ${run}`, clientId: `p1-${run}` });
check(p1.seq === 1 && p1.sender === alice.im.user, "alice publishes a post");
check(!!(await bob.wait((m) => m.id === p1.id)) && !!(await carol.wait((m) => m.id === p1.id)), "both subscribers receive it in realtime");
await sleep(300);
check(dave.got(ch.id).length === 0, "dave, who does not subscribe, receives nothing");
const again = await alice.im.publish(slug, { body: "ignored", clientId: `p1-${run}` });
check(again.id === p1.id, "a retry with the same clientId returns the same post");
check((await bob.im.messages(ch.id)).some((m) => m.id === p1.id), "the post is in the history of the subscriber");
check(await status(bob.im.publish(slug, { body: "I try" })) === 403, "a subscriber can't publish (403)");
check(await status(bob.im.send({ conversation: ch.id, body: "I try" }).promise) === 403, "nor with the plain send of the conversation (403)");
check(await status(bob.im.react(p1.id, "👍")) === 200, "a subscriber can react to a post");
check((await alice.im.messages(ch.id)).find((m) => m.id === p1.id).reactions.length === 1, "the publisher sees the reaction");
const bobView = (await bob.im.subscriptions()).find((c) => c.id === ch.id);
check(bobView && bobView.kind === "channel" && bobView.unread === 1 && bobView.lastMessage.body.startsWith("Version 1"), "the channel is in the list of the subscriber with 1 unread post", `${bobView && bobView.unread}`);
await bob.im.markRead(ch.id);
check((await bob.im.subscriptions()).find((c) => c.id === ch.id).unread === 0, "reading the channel clears the unread counter");
check((await bob.im.conversations("?kind=chat")).every((c) => c.id !== ch.id), "kind=chat leaves the channels out of the chats");

// ---- who sees whom ----
const subs = await alice.im.subscribers(ch.id);
check(subs.total === 3 && subs.items.length === 3, "the owner lists the subscribers", String(subs.total));
check(await status(bob.im.subscribers(ch.id)) === 403, "a subscriber can't list the subscribers (403)");
const bobConv = await bob.im.conversation(ch.id);
check(bobConv.members.length === 1 && bobConv.members[0].user === alice.im.user && bobConv.memberCount === 3, "a subscriber sees the publishers and the number of subscribers only");

// ---- media post ----
const att = { type: "image", url: "https://example.com/a.png", name: "a.png", mime: "image/png", size: 1234 };
const pm = await alice.im.publish(slug, { body: "", metadata: { attachments: [att] } });
const got = await bob.wait((m) => m.id === pm.id);
check(!!got && got.metadata.attachments[0].name === "a.png", "a post with an attachment and no text arrives with its metadata");
check((await bob.im.subscriptions()).find((c) => c.id === ch.id).lastMessage.media === "image", "the preview of a media post says image");

// ---- offline subscriber catches up ----
carol.im.close();
await sleep(300);
const missed = [];
for (let i = 1; i <= 3; i++) missed.push(await alice.im.publish(slug, { body: `while you were away ${i}` }));
carol.im.connect(); await new Promise((r) => carol.im.on("synced", r)); await sleep(500);
const hist = await carol.im.messages(ch.id);
check(missed.every((m) => hist.some((h) => h.id === m.id)), "a subscriber that was offline gets the posts it missed");
check(missed.every((m) => carol.inbox.some((h) => h.id === m.id)), "and receives them as events after reconnecting (sync)");

// ---- co-publisher ----
await alice.im.api("PATCH", `/api/im/conversations/${ch.id}/members/${bob.im.user}`, { role: "admin" });
const pb = await bob.im.publish(slug, { body: "posted by a co-publisher" });
check(pb.sender === bob.im.user && !!(await carol.wait((m) => m.id === pb.id)), "an admin publishes too and the subscribers receive it");

// ---- slug, visibility, conflicts ----
check(await status(bob.im.updateChannel(ch.id, { slug: "taken-" + run })) === 403, "only the owner changes the slug (403 for an admin)");
const other = await bob.im.createChannel({ name: "Other", slug: `other-${run}` });
check(await status(alice.im.createChannel({ name: "Dup", slug: `other-${run}` })) === 409, "a slug can be used once (409)");
check(await status(alice.im.createChannel({ name: "Bad", slug: "A b" })) === 400, "an invalid slug is refused (400)");
await bob.im.deleteChannel(other.id);

// ---- private channel with an invite code ----
const priv = await alice.im.createChannel({ name: "Inner circle", slug: `inner-${run}`, public: false });
check(!!priv.inviteCode && !priv.public, "a private channel has an invite code, shown to its owner");
check((await dave.im.discoverChannels({ q: `inner-${run}` })).length === 0, "a private channel is not in the discovery");
check(await status(dave.im.channelInfo(priv.id)) === 404 && await status(dave.im.subscribe(priv.slug)) === 404, "and does not exist for a user without the code (404)");
check(await status(dave.im.subscribe(priv.slug, "wrong-code")) === 404, "a wrong code is refused (404)");
check((await dave.im.subscribe(priv.slug, priv.inviteCode)).id === priv.id, "the invite code subscribes a user");
const code2 = await alice.im.inviteCode(priv.id);
check(code2 !== priv.inviteCode && await status(bob.im.subscribe(priv.slug, priv.inviteCode)) === 404, "a new code replaces the old one");
await alice.im.revokeInvite(priv.id);
check(await status(bob.im.subscribe(priv.slug, code2)) === 404, "a revoked code does not work any more");
const pp = await alice.im.publish(priv.id, { body: "for the circle only" });
check(!!(await dave.wait((m) => m.id === pp.id)) && bob.got(priv.id).length === 0, "only the members of the private channel get its posts");
check(await status(alice.im.updateChannel(priv.id, { public: true })) === 200 && (await dave.im.discoverChannels({ q: `inner-${run}` })).length === 1, "the owner can make it public");

// ---- a user feed: follow a user ----
const feed = await alice.im.feed();
check(feed.channel && !!feed.feed && feed.feed === alice.im.user && feed.public, "every user has a feed channel (made on first use)");
check((await alice.im.feed()).id === feed.id, "it is the same channel every time");
await bob.im.follow(alice.im.user); await dave.im.follow("alice@example.com");
const f1 = await alice.im.publish(feed.id, { body: `status update ${run}` });
check(!!(await bob.wait((m) => m.id === f1.id)) && !!(await dave.wait((m) => m.id === f1.id)), "the followers of a user receive what the user posts to the feed");
await sleep(200);
check(carol.got(feed.id).length === 0, "a user who does not follow gets nothing");
await bob.im.unfollow(alice.im.user);
const f2 = await alice.im.publish(feed.id, { body: "second update" });
await dave.wait((m) => m.id === f2.id); await sleep(200);
check(!bob.inbox.some((m) => m.id === f2.id) && dave.inbox.some((m) => m.id === f2.id), "an unfollowed user receives no more posts");
check(await status(alice.im.follow(alice.im.user)) === 400, "a user can't follow themselves (400)");
check((await carol.im.discoverChannels({ owner: alice.im.user })).some((c) => c.id === feed.id), "the feed of a user is found with the owner filter");

// ---- leaving and deleting ----
await carol.im.unsubscribe(slug);
const pl = await alice.im.publish(slug, { body: "after carol left" });
await bob.wait((m) => m.id === pl.id); await sleep(200);
check(!carol.inbox.some((m) => m.id === pl.id) && await status(carol.im.messages(ch.id)) === 404, "an unsubscribed user receives nothing and sees nothing");
check(await status(alice.im.unsubscribe(ch.id)) === 400, "the owner can't unsubscribe from the own channel (400)");
check(await status(bob.im.deleteChannel(ch.id)) === 403, "only the owner deletes a channel (403 for an admin)");
bob.events.length = 0;
await alice.im.deleteChannel(ch.id);
await sleep(500);
check(bob.events.some((e) => e.action === "deleted" && e.conversation === ch.id) && await status(bob.im.channelInfo(slug)) === 404, "deleting a channel tells the subscribers and removes it");

// ---- MCP ----
const mcp = async (token, name, args) => { const r = await (await fetch(BASE + "/api/mcp", { method: "POST", headers: { Authorization: token, "Content-Type": "application/json" }, body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: args } }) })).json(); return r.result.isError ? { error: r.result.content[0].text } : JSON.parse(r.result.content[0].text); };
const mc = await mcp(alice.im.token, "im_channel", { action: "create", name: "Agent feed", slug: `agent-${run}` });
check(mc.channel && mc.slug === `agent-${run}`, "MCP im_channel create");
await mcp(bob.im.token, "im_channel", { action: "subscribe", id: `agent-${run}` });
const mp = await mcp(alice.im.token, "im_channel", { action: "publish", id: `agent-${run}`, body: "hello from an agent" });
check(!!(await bob.wait((m) => m.id === mp.id)), "an agent publishes with MCP and the subscriber receives it");
check((await mcp(bob.im.token, "im_channel", { action: "list" })).items.some((c) => c.slug === `agent-${run}`), "MCP im_channel list shows the subscriptions");
check((await mcp(dave.im.token, "im_channel", { action: "publish", id: `agent-${run}`, body: "x" })).error !== undefined, "MCP refuses a post of a non subscriber");
await alice.im.deleteChannel(`agent-${run}`);

// ---- fan-out to many subscribers (needs an administrator to create the users) ----
if (process.env.ADMIN_EMAIL && FAN > 0) {
  const adminRes = await (await fetch(`${BASE}/api/collections/_superusers/auth-with-password`, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ identity: process.env.ADMIN_EMAIL, password: process.env.ADMIN_PASSWORD }) })).json();
  const created = [];
  for (let i = 0; i < FAN; i++) {
    const email = `fan${i}-${run}@example.com`;
    const r = await fetch(`${BASE}/api/admin/users`, { method: "POST", headers: { Authorization: adminRes.token, "Content-Type": "application/json" }, body: JSON.stringify({ email, password: PASSWORD, passwordConfirm: PASSWORD, name: `fan${i}` }) });
    if (r.ok) created.push({ email, id: (await r.json()).id });
  }
  const fans = await Promise.all(created.map((u) => Client.create(u.email, u.email)));
  const big = await alice.im.createChannel({ name: "Big", slug: `big-${run}` });
  await Promise.all(fans.map((f) => f.im.subscribe(big.id)));
  check((await alice.im.channelInfo(big.id)).subscribers === fans.length + 1, `${fans.length} users subscribe`);
  const t0 = Date.now(); const one = await alice.im.publish(big.id, { body: "to everybody" });
  const all = await Promise.all(fans.map((f) => f.wait((m) => m.id === one.id, 15000)));
  check(all.every(Boolean), `one post reaches ${fans.length} connected subscribers`, `${Date.now() - t0} ms`);
  const burst = []; for (let i = 0; i < 20; i++) burst.push(alice.im.publish(big.id, { body: `burst ${i}`, clientId: `b${i}-${run}` }));
  const posted = await Promise.all(burst);
  await Promise.all(fans.map((f) => f.wait((m) => m.id === posted[19].id && posted.every((p) => f.inbox.some((x) => x.id === p.id)), 15000)));
  const ok = fans.every((f) => posted.every((p) => f.inbox.some((x) => x.id === p.id)));
  check(ok, "a burst of 20 posts reaches every subscriber, none lost");
  const seqs = fans[0].got(big.id).map((m) => m.seq); check(seqs.every((v, i) => i === 0 || v > seqs[i - 1]) && new Set(seqs).size === seqs.length, "in order, without duplicates");
  fans.forEach((f) => f.im.close());
  await alice.im.deleteChannel(big.id);
  for (const u of created) await fetch(`${BASE}/api/collections/users/records/${u.id}`, { method: "DELETE", headers: { Authorization: adminRes.token } });
} else console.log("(fan-out test skipped: set ADMIN_EMAIL and ADMIN_PASSWORD)");

for (const c of [alice, bob, carol, dave]) c.im.close();
console.log(`\n${pass} passed, ${fail} failed`); process.exit(fail ? 1 : 0);
