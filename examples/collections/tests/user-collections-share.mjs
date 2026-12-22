#!/usr/bin/env node
// Sharing, limits and the limits set by a superuser, for the private collections of the users.
//   PB_USER_COLLECTIONS=true PB_USER_COLLECTION_MAX_RECORDS=5 ./server serve
//   BASE=http://127.0.0.1:8099 SU_EMAIL=... SU_PASSWORD=... node user-collections-share.mjs
const BASE = (process.env.BASE || "http://127.0.0.1:8099").replace(/\/+$/, "");
const SU = { identity: process.env.SU_EMAIL || "root@test.local", password: process.env.SU_PASSWORD || "Passw0rd!234" };
const PW = "Passw0rd!234", run = Math.random().toString(36).slice(2, 8);
let pass = 0, fail = 0;
const check = (ok, what, extra = "") => { ok ? pass++ : fail++; console.log(`${ok ? "PASS" : "FAIL"}  ${what}${!ok && extra ? "  " + extra : ""}`); };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const api = async (method, path, token, body) => {
  const r = await fetch(BASE + path, { method, headers: { "Content-Type": "application/json", ...(token ? { Authorization: token } : {}) }, body: body ? JSON.stringify(body) : undefined });
  let data = null; try { data = await r.json(); } catch { /* none */ }
  return { status: r.status, data };
};
const mcp = async (token, name, args) => { const r = await api("POST", "/api/mcp", token, { jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: args } }); const res = r.data?.result; return res?.isError ? { isError: true, text: res.content?.[0]?.text } : res?.structuredContent ?? res; };
const login = async (coll, identity, password) => (await api("POST", `/api/collections/${coll}/auth-with-password`, null, { identity, password })).data;
const mkUser = async (n) => { const e = `${n}-${run}@example.com`; const c = await api("POST", "/api/collections/users/records", null, { email: e, password: PW, passwordConfirm: PW, name: n }); return { id: c.data.id, email: e, token: (await login("users", e, PW)).token }; };

const su = (await login("_superusers", SU.identity, SU.password)).token;
const [alice, bob, carol, dave] = await Promise.all(["alice", "bob", "carol", "dave"].map(mkUser));
const sp = (await api("GET", "/api/my/space", alice.token)).data;
const t = await api("POST", "/api/my/collections", alice.token, { name: "team", fields: [{ name: "title", type: "text" }, { name: "payload", type: "editor" }] });
const full = t.data.name;
const rec = (await api("POST", `/api/collections/${full}/records`, alice.token, { title: "secret plan" })).data;

// sharing
check((await api("GET", `/api/collections/${full}/records`, bob.token)).data?.items?.length === 0, "before sharing bob sees nothing");
check((await api("PUT", `/api/my/collections/team/shares`, alice.token, { user: bob.email, permission: "read" })).status === 200, "alice shares with bob by e-mail (read)");
check((await api("PUT", `/api/my/collections/team/shares`, alice.token, { user: carol.id, permission: "write" })).status === 200, "and with carol by id (write)");
check((await api("PUT", `/api/my/collections/team/shares`, alice.token, { user: "nobody@example.com" })).status === 404, "an unknown user is a 404");
check((await api("PUT", `/api/my/collections/team/shares`, alice.token, { user: alice.id })).status === 400, "not with herself");
check((await api("PUT", `/api/my/collections/team/shares`, alice.token, { user: dave.id, permission: "admin" })).status === 400, "only read or write");
check((await api("PUT", `/api/my/collections/team/shares`, su, { user: dave.id })).status === 403, "a superuser can't use /api/my");
const sh = (await api("GET", `/api/my/collections/team/shares`, alice.token)).data;
check(sh.items.length === 2 && sh.items.some((s) => s.permission === "read") && !JSON.stringify(sh).includes("@example.com"), "alice lists the shares (no e-mails)", JSON.stringify(sh));
const bl = (await api("GET", `/api/collections/${full}/records`, bob.token)).data;
check(bl.items.length === 1 && bl.items[0].title === "secret plan", "bob (read) lists the records");
check((await api("GET", `/api/collections/${full}/records/${rec.id}`, bob.token)).status === 200, "bob views a record");
check((await api("POST", `/api/collections/${full}/records`, bob.token, { title: "x" })).status >= 400, "bob can't create");
check((await api("PATCH", `/api/collections/${full}/records/${rec.id}`, bob.token, { title: "x" })).status === 404, "bob can't update");
check((await api("DELETE", `/api/collections/${full}/records/${rec.id}`, bob.token)).status === 404, "bob can't delete");
const cr = await api("POST", `/api/collections/${full}/records`, carol.token, { title: "from carol" });
check(cr.status === 200, "carol (write) creates a record", JSON.stringify(cr));
check((await api("PATCH", `/api/collections/${full}/records/${rec.id}`, carol.token, { title: "edited by carol" })).status === 200, "carol updates one");
check((await api("GET", `/api/collections/${full}/records`, alice.token)).data.items.length === 2, "alice sees both");
check((await api("GET", `/api/collections/${full}/records`, dave.token)).data?.items?.length === 0, "dave, not shared, sees nothing");
check((await api("PATCH", "/api/my/collections/team", carol.token, { fields: [{ name: "z", type: "text" }] })).status === 404, "carol can't change the fields");
check((await api("DELETE", "/api/my/collections/team", carol.token)).status === 404, "nor drop the table");
check((await api("PUT", `/api/my/collections/team/shares`, carol.token, { user: dave.id })).status === 404, "nor share it");
check((await api("GET", `/api/collections/${full}`, carol.token)).status === 403, "nor read the definition through /api/collections");

// shared with me
const sw = (await api("GET", "/api/my/shared", bob.token)).data;
check(sw.items.length === 1 && sw.items[0].name === full && sw.items[0].permission === "read" && sw.items[0].fields.some((f) => f.name === "title") && sw.items[0].owner === "alice", "bob lists the tables shared with him", JSON.stringify(sw).slice(0, 300));
check((await api("GET", `/api/my/shared/${full}`, carol.token)).data.permission === "write", "one shared table with its permission");
check((await api("GET", `/api/my/shared/${full}`, dave.token)).status === 404, "dave doesn't see it");
check((await api("GET", "/api/my/collections", bob.token)).data.items.length === 0, "a shared table is not in bob's own list");
const m = await mcp(carol.token, "my_collection", { action: "shared" });
check(m.items?.length === 1, "MCP: shared", JSON.stringify(m).slice(0, 200));
check(JSON.stringify(await mcp(carol.token, "records_list", { collection: full })).includes("from carol"), "MCP: the AI of carol reads the shared table");
const ms = await mcp(alice.token, "my_collection", { action: "share", name: "team", user: dave.email, permission: "read" });
check(ms.permission === "read", "MCP: share", JSON.stringify(ms).slice(0, 200));
check((await mcp(alice.token, "my_collection", { action: "shares", name: "team" })).items.length === 3, "MCP: shares");
check((await mcp(alice.token, "my_collection", { action: "unshare", name: "team", user: dave.id })).unshared === true, "MCP: unshare");
check((await api("GET", `/api/collections/${full}/records`, dave.token)).data?.items?.length === 0, "dave is out again");

// change and remove a share
await api("PUT", `/api/my/collections/team/shares`, alice.token, { user: bob.id, permission: "write" });
check((await api("POST", `/api/collections/${full}/records`, bob.token, { title: "now writes" })).status === 200, "a share can be raised to write");
check((await api("DELETE", `/api/my/collections/team/shares/${bob.id}`, alice.token)).status === 204, "alice removes bob");
check((await api("GET", `/api/collections/${full}/records`, bob.token)).data?.items?.length === 0, "bob has lost access at once");
check((await api("DELETE", `/api/my/shared/${full}`, carol.token)).status === 204, "carol leaves the table herself");
check((await api("GET", `/api/collections/${full}/records`, carol.token)).data?.items?.length === 0, "and has no access");
const limitsCap = await api("POST", "/api/my/collections", alice.token, { name: "tiny", fields: [{ name: "a", type: "text" }] });
// share limit through the general limits
await api("PUT", "/api/admin/user-collections/limits", su, { user: "general", maxShares: 1 });
await api("PUT", `/api/my/collections/team/shares`, alice.token, { user: bob.id });
const s2 = await api("PUT", `/api/my/collections/team/shares`, alice.token, { user: carol.id });
check(s2.status === 400 && /at most 1/.test(s2.data.message), "the share limit applies", JSON.stringify(s2));
await api("PUT", "/api/admin/user-collections/limits", su, { user: "general", maxShares: null });
await api("DELETE", `/api/my/collections/team/shares/${bob.id}`, alice.token);

// limits: the records of a table (server default of this test: 5)
const cnt = await api("POST", "/api/my/collections", bob.token, { name: "cap", fields: [{ name: "n", type: "number" }] });
let created = 0, lastStatus = 0;
for (let i = 0; i < 8; i++) { const r = await api("POST", `/api/collections/${cnt.data.name}/records`, bob.token, { n: i }); lastStatus = r.status; if (r.status === 200) created++; }
check(created === 5 && lastStatus === 403, "a table holds at most 5 records here (the server default)", `${created}/${lastStatus}`);
// the superuser raises it for bob only
const set = await api("PUT", "/api/admin/user-collections/limits", su, { user: bob.email, maxRecords: 8, note: "trusted" });
check(set.status === 200 && set.data.effective.maxRecords === 8 && set.data.override.maxRecords === 8, "a superuser sets 8 records for bob", JSON.stringify(set.data));
await sleep(100);
let more = 0; for (let i = 0; i < 6; i++) { if ((await api("POST", `/api/collections/${cnt.data.name}/records`, bob.token, { n: 100 + i })).status === 200) more++; }
check(more === 3, "bob can write until 8 (3 more)", String(more));
check((await api("GET", "/api/my/space", bob.token)).data.limits.maxRecords === 8 && (await api("GET", "/api/my/space", carol.token)).data.limits.maxRecords === 5, "space shows the limits: bob 8, carol the default 5");
// general limit, then the user limit wins
await api("PUT", "/api/admin/user-collections/limits", su, { user: "general", maxRecords: 6, maxCollections: 2 });
check((await api("GET", "/api/my/space", carol.token)).data.limits.maxRecords === 6, "the general limit replaces the server default for everybody");
check((await api("GET", "/api/my/space", bob.token)).data.limits.maxRecords === 8, "but not the limit of a single user");
check((await api("GET", "/api/my/space", carol.token)).data.maxCollections === 2, "the general limit of tables");
const lst = (await api("GET", "/api/admin/user-collections/limits", su)).data;
check(lst.general?.maxRecords === 6 && lst.users.some((u) => u.user === bob.id) && lst.environment.maxRecords === 5, "a superuser lists the limits", JSON.stringify(lst).slice(0, 300));
check((await api("GET", "/api/admin/user-collections/limits", alice.token)).status === 403, "regular users can't read or set the limits");
check((await api("PUT", "/api/admin/user-collections/limits", alice.token, { maxRecords: 1000000 })).status === 403, "nor change them");
check((await api("PUT", "/api/admin/user-collections/limits", su, { user: bob.id, maxRecords: 0 })).status === 400, "0 is not a limit");
check((await api("PUT", "/api/admin/user-collections/limits", su, { user: bob.id })).status === 400, "something to set is needed");
check((await api("PUT", "/api/admin/user-collections/limits", su, { user: "nobody@example.com", maxRecords: 3 })).status === 404, "an unknown user is a 404");
const mg = await mcp(su, "user_collection_limits", { action: "set", user: carol.email, maxCollections: -1 });
check(mg.effective?.maxCollections === "unlimited", "MCP: unlimited (-1) for carol", JSON.stringify(mg).slice(0, 250));
check((await mcp(su, "user_collection_limits", { action: "get", user: bob.id })).usage?.tables?.length >= 1, "MCP: get shows the usage");
check((await mcp(alice.token, "user_collection_limits", { action: "get" }))?.isError === true || !(await mcp(alice.token, "user_collection_limits", { action: "get" }))?.general, "MCP: not for regular users");
check((await mcp(su, "user_collection_limits", { action: "usage" })).items.length >= 1, "MCP: usage");
check((await mcp(su, "user_collection_limits", { action: "clear", user: carol.id })).cleared === true, "MCP: clear the limit of carol");
check((await api("GET", "/api/my/space", carol.token)).data.maxCollections === 2, "carol is back to the general limit");
await api("DELETE", "/api/admin/user-collections/limits/general", su);
check((await api("GET", "/api/my/space", carol.token)).data.limits.maxRecords === 5, "clearing the general limits goes back to the server default");
await api("DELETE", `/api/admin/user-collections/limits/${bob.id}`, su);

// storage: 1 MB for alice
await api("PUT", "/api/admin/user-collections/limits", su, { user: alice.id, storageMB: 1, maxRecords: -1 });
const blob = (await import("node:crypto")).randomBytes(110000).toString("base64"); // random: PostgreSQL can't compress it
let ok = 0, refused = 0;
for (let i = 0; i < 12; i++) { const r = await api("POST", `/api/collections/${full}/records`, alice.token, { title: "big" + i, payload: blob }); if (r.status === 200) ok++; else { refused++; if (refused === 1) check(/storage/.test(r.data?.message || ""), "the refusal says the storage is full", JSON.stringify(r.data)); } if (i === 7) await sleep(5500); }
check(ok >= 7 && ok < 12 && refused >= 1, "alice's 1 MB of storage fills up and then refuses new records", `${ok} ok / ${refused} refused`);
const us = (await api("GET", "/api/my/space", alice.token)).data.usage;
check(us.bytes > 1000000 && us.limitMB === 1, "space shows the usage", JSON.stringify(us).slice(0, 200));
check((await api("GET", "/api/admin/user-collections/usage", su)).data.items.some((u) => u.user === alice.id && u.limitMB === 1), "a superuser sees the usage of every user");
const ids = (await api("GET", `/api/collections/${full}/records?perPage=50&filter=${encodeURIComponent('title ~ "big"')}`, alice.token)).data.items.map((r) => r.id);
let delOk = 0; for (const id of ids) if ((await api("DELETE", `/api/collections/${full}/records/${id}`, alice.token)).status === 204) delOk++;
check(ids.length > 0 && delOk === ids.length, "deleting still works when the storage is full", `${delOk}/${ids.length}`);
await sleep(5500);
check((await api("POST", `/api/collections/${full}/records`, alice.token, { title: "after cleanup" })).status === 200, "after the cleanup alice can write again");
await api("PUT", "/api/admin/user-collections/limits", su, { user: alice.id, maxFields: 40 });

// deleting a shared user / the owner
await api("PUT", `/api/my/collections/team/shares`, alice.token, { user: dave.id, permission: "read" });
check((await api("DELETE", `/api/collections/users/records/${dave.id}`, su)).status === 204, "a superuser deletes dave");
check((await api("GET", `/api/my/collections/team/shares`, alice.token)).data.items.every((s) => s.user !== dave.id), "his share goes with him");
check((await api("DELETE", `/api/collections/users/records/${alice.id}`, su)).status === 204, "and alice");
check((await api("GET", `/api/my/shared`, bob.token)).data.items.length === 0 && (await api("GET", `/api/collections/${full}`, su)).status === 404, "her table and its shares are gone");
check((await api("GET", "/api/admin/user-collections/limits", su)).data.users.every((u) => u.user !== alice.id), "the limits of a deleted user go with the user");
for (const u of [bob, carol]) await api("DELETE", `/api/collections/users/records/${u.id}`, su);

console.log(`\n${pass} passed, ${fail} failed`);
process.exit(fail ? 1 : 0);
