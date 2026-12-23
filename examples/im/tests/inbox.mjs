#!/usr/bin/env node
// Inbox check: GET /api/im/unread and its long poll (wait=N), the member count, and the limits of a removed member.
//
//   BASE=http://127.0.0.1:8099 ADMIN_EMAIL=... ADMIN_PASSWORD=... node inbox.mjs     (creates its own users, then deletes them)
const BASE = (process.env.BASE || "http://127.0.0.1:8099").replace(/\/+$/, "");
const ADMIN = process.env.ADMIN_EMAIL || "root@test.local", ADMIN_PASSWORD = process.env.ADMIN_PASSWORD || "Passw0rd!234";
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
let passed = 0, failed = 0;
function check(ok, name, info = "") { ok ? passed++ : failed++; console.log(`${ok ? "PASS" : "FAIL"}  ${name}${ok ? "" : "  " + info}`); }
async function api(method, path, token, body) {
    const r = await fetch(BASE + path, { method, headers: { "Content-Type": "application/json", ...(token ? { Authorization: token } : {}) }, body: body ? JSON.stringify(body) : undefined });
    const t = await r.text();
    let data = null; try { data = JSON.parse(t); } catch {}
    return { status: r.status, data };
}
const su = (await api("POST", "/api/collections/_superusers/auth-with-password", null, { identity: ADMIN, password: ADMIN_PASSWORD })).data.token;
const run = Date.now().toString(36);
async function user(name) {
    const email = `${name}-${run}@inbox.test`;
    const c = await api("POST", "/api/collections/users/records", su, { email, password: "Passw0rd!234", passwordConfirm: "Passw0rd!234", name });
    const a = await api("POST", "/api/collections/users/auth-with-password", null, { identity: email, password: "Passw0rd!234" });
    return { id: c.data.id, token: a.data.token, name };
}
const [ann, ben, cat] = [await user("ann"), await user("ben"), await user("cat")];
const unread = async (u, wait = 0) => (await api("GET", `/api/im/unread?limit=50${wait ? "&wait=" + wait : ""}`, u.token)).data.items;
const read = (u, c) => api("POST", `/api/im/conversations/${c}/read`, u.token, {});
const send = (u, c, body) => api("POST", `/api/im/conversations/${c}/messages`, u.token, { body });
// starts a long poll, does something, returns what the poll answered and how long after the action
async function poll(u, action) {
    const waiting = unread(u, 20);
    await sleep(700);
    const t = Date.now();
    await action();
    return { items: await waiting, ms: Date.now() - t };
}

try {
    const dm = (await api("POST", "/api/im/conversations", ann.token, { peer: ben.id })).data.id;
    check((await unread(ben)).length === 0, "a new conversation has nothing unread");

    for (const body of ["one", "two", "three"]) await send(ann, dm, body);
    let items = await unread(ben);
    check(items.length === 1 && items[0].unread === 3 && items[0].title === "ann" && items[0].messages.map((m) => m.body).join() === "one,two,three", "the unread messages come oldest first", JSON.stringify(items));
    items = (await api("GET", "/api/im/unread?limit=2", ben.token)).data.items;
    check(items[0].messages.map((m) => m.body).join() === "one,two", "a limited answer has the oldest ones", JSON.stringify(items));
    check((await unread(ann)).length === 0, "the sender has nothing unread");
    await read(ben, dm);
    check((await unread(ben)).length === 0, "nothing is left after reading");

    let r = await poll(ben, () => send(ann, dm, "wake"));
    check(r.ms < 3000 && r.items.length === 1 && r.items[0].conversation === dm && r.items[0].title === "ann" && r.items[0].messages[0].body === "wake" && r.items[0].unread === 1, "a long poll wakes with the new message", JSON.stringify(r));
    await read(ben, dm);

    const group = (await api("POST", "/api/im/groups", ann.token, { name: "g-" + run, members: [ben.id, cat.id] })).data.id;
    for (const u of [ben, cat]) await read(u, group);
    const count = async () => (await api("GET", `/api/im/conversations/${group}`, ann.token)).data.memberCount;
    check((await count()) === 3, "the group counts its members");
    r = await poll(cat, () => send(ben, group, "hello group"));
    check(r.ms < 3000 && r.items[0]?.title === "g-" + run && r.items[0].kind === "group" && r.items[0].messages[0].sender === ben.id, "a long poll wakes for a group message", JSON.stringify(r));
    await read(cat, group);

    await api("DELETE", `/api/im/conversations/${group}/members/${cat.id}`, ann.token);
    check((await count()) === 2, "a removed member is not counted");
    check((await send(cat, group, "still here?")).status === 404, "a removed member can't post, at once");
    await send(ben, group, "without cat");
    check((await unread(cat)).length === 0, "a removed member gets nothing");

    const ch = (await api("POST", "/api/im/channels", ann.token, { name: "c-" + run, slug: "inbox-" + run, public: true })).data.id;
    for (const u of [ben, cat]) await api("POST", `/api/im/channels/inbox-${run}/subscribe`, u.token, {});
    const view = async () => (await api("GET", `/api/im/channels/inbox-${run}`, ann.token)).data;
    check((await view()).subscribers === 3, "the channel counts its subscribers", JSON.stringify(await view()));
    await read(ben, group);
    for (const u of [ben, cat]) await read(u, ch);
    r = await poll(cat, () => send(ann, ch, "news"));
    check(r.ms < 3000 && r.items[0]?.conversation === ch && r.items[0].messages[0].body === "news", "a long poll wakes for a channel post", JSON.stringify(r));
    await api("DELETE", `/api/im/channels/inbox-${run}/subscribe`, cat.token);
    check((await view()).subscribers === 2, "an unsubscribed user is not counted");

    await read(ben, ch);
    await api("PATCH", `/api/im/conversations/${dm}`, ben.token, { archived: true });
    r = await poll(ben, async () => { await send(ann, dm, "archived"); await sleep(300); await send(ann, ch, "after"); });
    check(r.items.length === 1 && r.items[0].conversation === ch, "an archived conversation doesn't wake the poll", JSON.stringify(r));
} finally {
    for (const u of [ann, ben, cat]) await api("DELETE", `/api/collections/users/records/${u.id}`, su);
}
console.log(`\n${passed} passed, ${failed} failed`);
process.exit(failed ? 1 : 0);
