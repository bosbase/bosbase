#!/usr/bin/env node
// Private collections of the regular users: each user creates tables of their own (<prefix><name>) that only they can use.
//   PB_USER_COLLECTIONS=true PB_USER_COLLECTIONS_MAX=3 ./server serve
//   BASE=http://127.0.0.1:8099 SU_EMAIL=... SU_PASSWORD=... node user-collections.mjs
const BASE = (process.env.BASE || "http://127.0.0.1:8099").replace(/\/+$/, "");
const SU = { identity: process.env.SU_EMAIL || "root@test.local", password: process.env.SU_PASSWORD || "Passw0rd!234" };
const PW = "Passw0rd!234", run = Math.random().toString(36).slice(2, 8);
let pass = 0, fail = 0;
const check = (ok, what, extra = "") => { ok ? pass++ : fail++; console.log(`${ok ? "PASS" : "FAIL"}  ${what}${!ok && extra ? "  " + extra : ""}`); };
const api = async (method, path, token, body) => {
  const r = await fetch(BASE + path, { method, headers: { "Content-Type": "application/json", ...(token ? { Authorization: token } : {}) }, body: body ? JSON.stringify(body) : undefined });
  let data = null; try { data = await r.json(); } catch { /* none */ }
  return { status: r.status, data };
};
const mcp = async (token, name, args) => { const r = await api("POST", "/api/mcp", token, { jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: args } }); const res = r.data?.result; return res?.isError ? { isError: true, text: res.content?.[0]?.text } : res?.structuredContent ?? res; };
const login = async (coll, identity, password) => (await api("POST", `/api/collections/${coll}/auth-with-password`, null, { identity, password })).data;
const mkUser = async (n) => { const c = await api("POST", "/api/collections/users/records", null, { email: `${n}-${run}@example.com`, password: PW, passwordConfirm: PW, name: n }); const l = await login("users", `${n}-${run}@example.com`, PW); return { id: c.data.id, token: l.token }; };

const su = (await login("_superusers", SU.identity, SU.password)).token;
const alice = await mkUser("alice"), bob = await mkUser("bob");

// space and names
const sp = (await api("GET", "/api/my/space", alice.token)).data;
check(/^u[a-z2-7]{8}_$/.test(sp.prefix) && sp.maxCollections === 3 && sp.collections.length === 0, "alice gets a short prefix", JSON.stringify(sp));
check((await api("GET", "/api/my/space", alice.token)).data.prefix === sp.prefix, "the prefix is stable");
const bsp = (await api("GET", "/api/my/space", bob.token)).data;
check(bsp.prefix !== sp.prefix, "another user has another prefix");
check((await api("GET", "/api/my/space", su)).status === 403, "a superuser uses /api/collections instead");
check((await api("GET", "/api/my/space")).status === 401 || (await api("GET", "/api/my/space")).status === 403, "no anonymous access");

const notes = await api("POST", "/api/my/collections", alice.token, { name: "notes", fields: [
  { name: "title", type: "text", required: true, max: 100 }, { name: "body", type: "editor" }, { name: "done", type: "bool" },
  { name: "score", type: "number", min: 0 }, { name: "tags", type: "select", values: ["a", "b", "c"], maxSelect: 2 }, { name: "meta", type: "json" } ],
  indexes: [{ fields: ["title"], unique: false }] });
check(notes.status === 200 && notes.data.name === sp.prefix + "notes" && notes.data.shortName === "notes", "alice creates her table notes", JSON.stringify(notes));
check(notes.data.name.length < 63 && notes.data.indexes.length === 1 && notes.data.indexes[0].length < 200, "the table name is short");
const full = notes.data.name;
check((await api("POST", "/api/my/collections", alice.token, { name: "NOTES2", fields: [{ name: "a", type: "text" }] })).status === 200, "the name is lower cased (NOTES2 -> notes2)");
check((await api("POST", "/api/my/collections", alice.token, { name: sp.prefix + "notes", fields: [{ name: "a", type: "text" }] })).status === 400, "the same name twice is refused");

// bad names, types, injection
const bad = async (name, fields, what) => check((await api("POST", "/api/my/collections", bob.token, { name, fields })).status === 400, what);
await bad("x".repeat(41), [{ name: "a", type: "text" }], "a name of 41 characters is refused");
await bad("1abc", [{ name: "a", type: "text" }], "a name starting with a digit is refused");
await bad("a-b", [{ name: "a", type: "text" }], "a name with a hyphen is refused");
await bad("a b; drop table users", [{ name: "a", type: "text" }], "SQL in the name is refused");
await bad("t1", [{ name: "f", type: "file" }], "a file field is not available");
await bad("t1", [{ name: "f", type: "password" }], "a password field is not available");
await bad("t1", [{ name: "f", type: "vector" }], "a vector field is not available");
await bad("t1", [{ name: "a`; drop table users; --", type: "text" }], "SQL in a field name is refused");
await bad("t1", [{ name: "r", type: "relation", collection: "users" }], "a relation to a system table is refused");
await bad("t1", [{ name: "r", type: "relation", collection: full }], "a relation to the table of another user is refused");
await bad("t1", [], "a table needs a field");
check((await api("POST", "/api/my/collections", bob.token, { name: "t1", fields: [{ name: "a", type: "text" }], indexes: [{ fields: ["nope"] }] })).status === 400, "an index on an unknown field is refused");
check((await api("POST", "/api/my/collections", bob.token, { name: "t1", fields: [{ name: "a", type: "text" }], listRule: "", viewRule: "" })).data?.name && (await api("GET", `/api/collections/${bsp.prefix}t1/records`, null)).data?.items?.length === 0, "rules in the body are ignored: the table is not public");
const long = "l".repeat(40);
check((await api("POST", "/api/my/collections", bob.token, { name: long, fields: [{ name: "a", type: "text" }] })).data?.name?.length === 50, "the longest name (40) gives 50 characters in all");

// the rules: only the owner
const rec = await api("POST", `/api/collections/${full}/records`, alice.token, { title: "first", body: "<p>hi</p>", done: false, score: 3, tags: ["a"], meta: { x: 1 } });
check(rec.status === 200 && rec.data.title === "first", "alice creates a record", JSON.stringify(rec));
check((await api("GET", `/api/collections/${full}/records`, alice.token)).data.items.length === 1, "alice lists her records");
check((await api("GET", `/api/collections/${full}/records?filter=score>1&sort=-created`, alice.token)).data.items.length === 1, "filter and sort work");
check((await api("PATCH", `/api/collections/${full}/records/${rec.data.id}`, alice.token, { done: true })).data?.done === true, "alice updates it");
const bl = await api("GET", `/api/collections/${full}/records`, bob.token);
check(bl.status !== 200 || bl.data.items.length === 0, "bob sees nothing of alice's table", JSON.stringify(bl));
check((await api("GET", `/api/collections/${full}/records/${rec.data.id}`, bob.token)).status === 404, "bob can't view a record");
check((await api("POST", `/api/collections/${full}/records`, bob.token, { title: "x" })).status >= 400, "bob can't create in it");
check((await api("PATCH", `/api/collections/${full}/records/${rec.data.id}`, bob.token, { title: "hacked" })).status === 404, "bob can't update");
check((await api("DELETE", `/api/collections/${full}/records/${rec.data.id}`, bob.token)).status === 404, "bob can't delete");
check((await api("GET", `/api/collections/${full}/records`)).status !== 200 || (await api("GET", `/api/collections/${full}/records`)).data.items.length === 0, "an anonymous visitor sees nothing");
check((await api("GET", `/api/collections/${full}`, bob.token)).status === 403, "bob can't read the definition through /api/collections");
check((await api("PATCH", `/api/collections/${full}`, alice.token, { listRule: "" })).status === 403, "alice can't change the rules through /api/collections");
check((await api("GET", "/api/my/collections/" + full, bob.token)).status === 404, "bob can't read it through /api/my");
check((await api("DELETE", "/api/my/collections/notes", bob.token)).status === 404, "bob can't drop it");

// limits and parallel creation
const par = await Promise.all([1, 2, 3, 4, 5].map((i) => api("POST", "/api/my/collections", alice.token, { name: "p" + i, fields: [{ name: "a", type: "text" }] })));
check(par.filter((r) => r.status === 200).length === 1 && (await api("GET", "/api/my/collections", alice.token)).data.items.length === 3, "five parallel creations stop at the limit of 3", par.map((r) => r.status).join(","));
const over = await api("POST", "/api/my/collections", alice.token, { name: "one_more", fields: [{ name: "a", type: "text" }] });
check(over.status === 400 && /at most 3/.test(over.data.message), "the limit is shown", JSON.stringify(over));
const many = await api("POST", "/api/my/collections", bob.token, { name: "wide", fields: Array.from({ length: 60 }, (_, i) => ({ name: "f" + i, type: "text" })) });
check(many.status === 400, "too many fields are refused");

// update
const up = await api("PATCH", "/api/my/collections/notes", alice.token, { fields: [{ name: "headline", renameFrom: "title", type: "text", required: true }, { name: "extra", type: "number" }], indexes: [{ fields: ["headline", "done"], unique: false }] });
check(up.status === 200 && up.data.fields.some((f) => f.name === "headline") && up.data.fields.some((f) => f.name === "extra") && up.data.fields.some((f) => f.name === "body"), "update: rename, add, keep the others", JSON.stringify(up.data).slice(0, 300));
check((await api("GET", `/api/collections/${full}/records/${rec.data.id}`, alice.token)).data.headline === "first", "the renamed field kept its data");
check((await api("PATCH", "/api/my/collections/notes", alice.token, { fields: [{ name: "extra", type: "text" }] })).status === 400, "the type of a field can't change");
const dm = await api("PATCH", "/api/my/collections/notes", alice.token, { fields: [{ name: "headline", type: "text" }], dropMissing: true });
check(dm.status === 200 && dm.data.fields.length === 1, "dropMissing removes the other fields", JSON.stringify(dm.data).slice(0, 200));
const rel = await api("POST", "/api/my/collections", bob.token, { name: "tasks", fields: [{ name: "t", type: "text" }, { name: "parent", type: "relation", collection: "t1" }] });
check(rel.status === 200, "a relation to one's own table works", JSON.stringify(rel));

// API key and MCP
const key = (await api("POST", "/api/api-keys", alice.token, { name: "ai" })).data;
const kt = "Bearer " + (key.key || key.apiKey);
check((await api("GET", "/api/my/space", kt)).data.prefix === sp.prefix, "an API key acts as the user");
const m1 = await mcp(kt, "my_collection", { action: "create", name: "memo", fields: [{ name: "text", type: "text" }] }).catch((e) => ({ isError: true, text: String(e) }));
check(m1.isError === true && /at most 3/.test(m1.text), "MCP my_collection: the limit applies", JSON.stringify(m1).slice(0, 200));
await api("DELETE", "/api/my/collections/notes2", kt);
const m2 = await mcp(kt, "my_collection", { action: "create", name: "memo", fields: [{ name: "text", type: "text" }, { name: "n", type: "number" }] });
check(m2.name === sp.prefix + "memo", "MCP creates a table", JSON.stringify(m2).slice(0, 200));
const m3 = await mcp(kt, "record_create", { collection: m2.name, data: { text: "from an AI", n: 7 } });
check(m3.text === "from an AI", "MCP record_create stores data", JSON.stringify(m3).slice(0, 200));
const m4 = await mcp(kt, "records_list", { collection: m2.name, filter: "n > 5" });
check(JSON.stringify(m4).includes("from an AI"), "MCP records_list reads it");
check((await mcp(kt, "my_collection", { action: "list" })).items.length === 3, "MCP list");
check((await mcp(bob.token, "records_list", { collection: m2.name }))?.isError === true || !JSON.stringify(await mcp(bob.token, "records_list", { collection: m2.name })).includes("from an AI"), "MCP: another user can't read it");
check((await mcp(kt, "my_collection", { action: "delete", name: "memo" })).deleted === true, "MCP deletes the table");
check((await api("GET", `/api/collections/${m2.name}`, su)).status === 404, "the table is gone");

// system view, superuser, and user deletion
const sc = (await api("GET", `/api/collections/${full}`, su)).data;
check(sc.name === full && sc.type === "base", "a superuser sees it as an ordinary collection");
check((await api("POST", "/api/collections", su, { name: "z".repeat(64), type: "base", fields: [{ name: "a", type: "text" }] })).status === 400, "a collection name over 63 characters is refused for everybody");
check((await api("DELETE", `/api/collections/users/records/${alice.id}`, su)).status === 204, "a superuser deletes alice");
check((await api("GET", `/api/collections/${full}`, su)).status === 404, "her tables are dropped with her");
await api("DELETE", `/api/collections/users/records/${bob.id}`, su);
check((await api("GET", `/api/collections/${bsp.prefix}t1`, su)).status === 404, "and bob's with bob");

console.log(`\n${pass} passed, ${fail} failed`);
process.exit(fail ? 1 : 0);
