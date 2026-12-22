#!/usr/bin/env node
// Shared memory spaces: who may replace a memory, disputes and the team memory of a session.
//   BASE=http://127.0.0.1:8099 node shared-memory.mjs
const BASE = (process.env.BASE || "http://127.0.0.1:8099").replace(/\/+$/, "");
const PW = "Passw0rd!234", run = Math.random().toString(36).slice(2, 8);
let pass = 0, fail = 0;
const check = (ok, what, extra = "") => { ok ? pass++ : fail++; console.log(`${ok ? "PASS" : "FAIL"}  ${what}${!ok && extra ? "  " + String(extra).slice(0, 400) : ""}`); };

const api = async (method, path, token, body) => {
  const r = await fetch(BASE + path, { method, headers: { "Content-Type": "application/json", ...(token ? { Authorization: token } : {}) }, body: body ? JSON.stringify(body) : undefined });
  let data = null; try { data = await r.json(); } catch { /* none */ }
  return { status: r.status, data };
};
const rpc = async (token, method, params) => (await api("POST", "/api/mcp", token, { jsonrpc: "2.0", id: 1, method, params })).data?.result;
const mcp = async (token, name, args) => { const res = await rpc(token, "tools/call", { name, arguments: args }); return res?.isError ? { isError: true, text: res.content?.[0]?.text } : res?.structuredContent ?? res; };
const mkUser = async (name) => {
  const email = `${name}-${run}@example.com`;
  const c = await api("POST", "/api/collections/users/records", null, { email, password: PW, passwordConfirm: PW, name });
  const l = await api("POST", "/api/collections/users/auth-with-password", null, { identity: email, password: PW });
  return { id: c.data.id, token: l.data.token };
};
const instructions = async (u) => (await rpc(u.token, "initialize", { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "test", version: "1" } })).instructions;
const found = async (u, args) => (await mcp(u.token, "memory_search", { mode: "keyword", ...args })).results || [];

const owner = await mkUser("olga"), member = await mkUser("mike"), outsider = await mkUser("otto");
const space = "team-" + run;
await mcp(owner.token, "space", { action: "create", name: space });
await mcp(member.token, "space", { action: "join", space });
await mcp(owner.token, "space_member", { action: "approve", space, memberId: member.id });

const rule = await mcp(owner.token, "memory_store", { space, title: "Deploy day", content: "Never deploy on Sundays.", description: "which day not to deploy" });
const plain = await mcp(owner.token, "memory_store", { space, title: "Currency", content: "Prices are integer cents." });

const ctx = await mcp(member.token, "memory_context", { project: "shop" });
const team = (ctx.teamIndex || []).join("\n");
check(team.includes(rule.id) && team.includes(plain.id) && team.includes("by olga") && team.includes(space), "the session context lists the team memory with authors, whatever the project", JSON.stringify(ctx.teamIndex));
check((await instructions(member)).includes(rule.id), "the initialize instructions list the team memory");
check(!(await instructions(outsider)).includes(rule.id), "an outsider gets no team memory");
check(!(await mcp(member.token, "memory_context", { includeSpaces: false })).teamIndex, "includeSpaces false leaves the team memory out");
check((await found(member, { query: "Sundays", project: "shop" })).some((r) => r.id === rule.id), "a project search finds shared memories saved without a project");

const challenge = await mcp(member.token, "memory_store", { space, title: "Deploy day changed", content: "Sundays are fine for deploying now.", supersedes: [rule.id] });
check(JSON.stringify(challenge.disputed) === JSON.stringify([rule.id]) && /disputed/.test(challenge.note), "a member can't replace the memory of another one: it is disputed", JSON.stringify(challenge));
const after = await found(owner, { space, query: "Sundays" });
const old = after.find((r) => r.id === rule.id);
check(!!old && after.some((r) => r.id === challenge.id), "both versions are still found");
check(old?.disputedBy?.[0]?.id === challenge.id && old.disputedBy[0].authorName === "mike", "the old one says who disputes it", JSON.stringify(old));
check(((await mcp(owner.token, "memory_get", { ids: [rule.id] })).items || [])[0]?.disputedBy?.length === 1, "memory_get shows the dispute");
check((await instructions(owner)).includes("DISPUTED by " + challenge.id), "the owner sees the dispute at the next session");
const spaceCtx = await mcp(member.token, "memory_context", { space });
check((spaceCtx.teamIndex || []).some((l) => l.includes("DISPUTED by " + challenge.id)), "the context of the space shows it", JSON.stringify(spaceCtx.teamIndex));

const settled = await mcp(owner.token, "memory_store", { space, title: "Deploy day settled", content: "Deploying on Sundays is allowed after 12:00.", supersedes: [rule.id, challenge.id] });
check(!settled.disputed, "the space owner settles it", JSON.stringify(settled));
const settledSearch = await found(member, { space, query: "Sundays" });
check(settledSearch.length === 1 && settledSearch[0].id === settled.id && !settledSearch[0].disputedBy, "only the settled version is left", JSON.stringify(settledSearch));

const mine = await mcp(member.token, "memory_store", { space, title: "Test browser", content: "We test in Firefox." });
const mine2 = await mcp(member.token, "memory_store", { space, title: "Test browser", content: "We test in Chromium.", supersedes: [mine.id] });
check(!mine2.disputed && (await found(owner, { space, query: "test browser Firefox Chromium" })).every((r) => r.id !== mine.id), "a member replaces their own memory", JSON.stringify(mine2));

const c2 = await mcp(member.token, "memory_store", { space, title: "Cents doubt", content: "Prices are decimals.", supersedes: [plain.id] });
await mcp(member.token, "memory_delete", { ids: [c2.id] });
check(!((await mcp(owner.token, "memory_get", { ids: [plain.id] })).items || [])[0]?.disputedBy, "a withdrawn memory no longer disputes");
check((await mcp(outsider.token, "memory_store", { space, content: "x", supersedes: [plain.id] })).isError, "an outsider can't dispute");

const keep = await mcp(owner.token, "memory_store", { space, title: "Port", content: "The API port is 80." });
const newer = await mcp(member.token, "memory_store", { space, title: "Port changed", content: "The API port is 8090.", supersedes: [keep.id] });
const byId = await mcp(member.token, "memory_get", { id: newer.id });
check((byId.items || [])[0]?.id === newer.id, "memory_get accepts a single id", JSON.stringify(byId));
const accepted = await mcp(owner.token, "memory_update", { space, id: newer.id, supersedes: [keep.id] });
const portSearch = await found(member, { space, query: "API port" });
check(!accepted.isError && portSearch.length === 1 && portSearch[0].id === newer.id, "a dispute is settled in favour of an existing memory", JSON.stringify([accepted, portSearch]));
check(!((await mcp(owner.token, "memory_get", { ids: [keep.id] })).items || [])[0]?.disputedBy, "the replaced memory is no longer disputed");

await mcp(owner.token, "space", { action: "delete", space });
console.log(`\n${pass} passed, ${fail} failed`);
process.exit(fail ? 1 : 0);
