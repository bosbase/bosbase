#!/usr/bin/env node
// Mailbox limit check: with MAIL_USER_ACCESS=true MAIL_MAX_ADDRESSES=1 every regular user gets one unique mailbox.
//   MAIL_USER_ACCESS=true MAIL_MAX_ADDRESSES=1 MAIL_SMTP_ADDR=off ./server serve
//   BASE=http://127.0.0.1:8099 SU_EMAIL=... SU_PASSWORD=... node mailboxes.mjs
const BASE = (process.env.BASE || "http://127.0.0.1:8099").replace(/\/+$/, "");
const SU = { identity: process.env.SU_EMAIL || "root@test.local", password: process.env.SU_PASSWORD || "Passw0rd!234" };
const PW = "Passw0rd!234", run = Math.random().toString(36).slice(2, 8), DOMAIN = `t${run}.example`;
let pass = 0, fail = 0;
const check = (ok, what, extra = "") => { ok ? pass++ : fail++; console.log(`${ok ? "PASS" : "FAIL"}  ${what}${!ok && extra ? "  " + extra : ""}`); };
const api = async (method, path, token, body) => {
  const r = await fetch(BASE + path, { method, headers: { "Content-Type": "application/json", ...(token ? { Authorization: token } : {}) }, body: body ? JSON.stringify(body) : undefined });
  let data = null; try { data = await r.json(); } catch { /* none */ }
  return { status: r.status, data };
};
const mcp = async (token, name, args) => { const r = await api("POST", "/api/mcp", token, { jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: args } }); return r.data?.result; };
const login = async (coll, identity, password) => (await api("POST", `/api/collections/${coll}/auth-with-password`, null, { identity, password })).data;
const mkUser = async (n) => { await api("POST", "/api/collections/users/records", null, { email: `${n}-${run}@example.com`, password: PW, passwordConfirm: PW, name: n }); return (await login("users", `${n}-${run}@example.com`, PW)).token; };

const su = (await login("_superusers", SU.identity, SU.password)).token;
check((await api("POST", "/api/mail/domains", su, { domain: DOMAIN })).status === 200, "a superuser adds the domain");
const [alice, bob, carol] = await Promise.all(["alice", "bob", "carol"].map(mkUser));

const st = (await api("GET", "/api/mail/status", alice)).data;
check(st.userAccess === true && st.maxAddresses === 1 && st.addresses === 0, "the status shows the limit and the use", JSON.stringify(st));

const a1 = await api("POST", "/api/mail/addresses", alice, { address: `alice.${run}@${DOMAIN}`, name: "Alice" });
check(a1.status === 200 && a1.data.address === `alice.${run}@${DOMAIN}`, "alice creates her mailbox", JSON.stringify(a1));
const a2 = await api("POST", "/api/mail/addresses", alice, { address: `alice2.${run}@${DOMAIN}` });
check(a2.status === 400 && /only one address/.test(a2.data?.message), "a second mailbox is refused (limit 1)", JSON.stringify(a2));
check((await api("GET", "/api/mail/status", alice)).data.addresses === 1, "the status counts it");

const par = await Promise.all([1, 2, 3, 4, 5].map((i) => api("POST", "/api/mail/addresses", bob, { address: `bob${i}.${run}@${DOMAIN}` })));
check(par.filter((r) => r.status === 200).length === 1, "five parallel requests create exactly one mailbox", par.map((r) => r.status).join(","));

const dup = await api("POST", "/api/mail/addresses", carol, { address: `ALICE.${run}@${DOMAIN.toUpperCase()}` });
check(dup.status === 400 && /already taken/.test(dup.data?.message), "a taken name is refused, whatever the case", JSON.stringify(dup));
check((await api("GET", "/api/mail/addresses", carol)).data.items.length === 0, "the refused request created nothing");
for (const bad of ["postmaster", "Admin", "support", "noreply", "abuse", "adm.in", "admin2", "sup.port", "admin+x", "my-bosbase-team", "BosBase"]) {
  const r = await api("POST", "/api/mail/addresses", carol, { address: `${bad}@${DOMAIN}` });
  check(r.status === 400 && /reserved/.test(r.data?.message), `the name ${bad} is reserved`, JSON.stringify(r));
}
// the exclusion list is a table: superusers manage it with the API and MCP
const list = (await api("GET", "/api/mail/reserved", su)).data.items;
check(list.length >= 40 && list.some((r) => r.pattern === "admin") && list.some((r) => r.pattern === "*bosbase*"), "the exclusion list has the defaults", String(list.length));
check((await api("GET", "/api/mail/reserved", carol)).status === 200, "users can read the list");
check((await api("POST", "/api/mail/reserved", carol, { pattern: "carolx" })).status === 403, "a regular user can't change the list");
check((await api("DELETE", `/api/mail/reserved/${list[0].id}`, carol)).status === 403, "nor delete an entry");
const add = await api("POST", "/api/mail/reserved", su, { pattern: `vip${run}*`, note: "test" });
check(add.status === 200 && add.data.pattern === `vip${run}*`, "a superuser adds a prefix pattern", JSON.stringify(add));
check((await api("POST", "/api/mail/addresses", carol, { address: `vip${run}-boss@${DOMAIN}` })).data?.message?.includes("reserved"), "the new entry works at once");
check((await api("GET", `/api/mail/reserved/check?address=vip${run}x@${DOMAIN}`, carol)).data.reserved === true && (await api("GET", `/api/mail/reserved/check?address=fine${run}@${DOMAIN}`, carol)).data.reserved === false, "check tells which names are reserved");
const mAdd = await mcp(su, "mail_reserved", { action: "add", pattern: "*scam*", note: "mcp" });
check(mAdd && !mAdd.isError, "MCP mail_reserved adds an entry", JSON.stringify(mAdd).slice(0, 200));
check(JSON.stringify(await mcp(su, "mail_reserved", { action: "check", address: "xscamy" })).includes("true"), "MCP check");
check((await mcp(carol, "mail_reserved", { action: "add", pattern: "zzz" }))?.isError === true, "MCP: a regular user can't add");
const items2 = (await api("GET", "/api/mail/reserved", su)).data.items;
for (const it of items2.filter((r) => r.pattern === `vip${run}*` || r.pattern === "*scam*")) check((await api("DELETE", `/api/mail/reserved/${it.id}`, su)).status === 204, "a superuser removes " + it.pattern);
check((await api("POST", "/api/mail/addresses", carol, { address: `vip${run}-boss@${DOMAIN}` })).status === 200, "after the removal the name is free");
await api("DELETE", `/api/mail/addresses/${(await api("GET", "/api/mail/addresses", carol)).data.items[0].id}`, carol);
check((await api("POST", "/api/mail/addresses", carol, { address: `bad name@${DOMAIN}` })).status === 400, "an invalid name is refused");
check((await api("POST", "/api/mail/addresses", carol, { address: `carol.${run}@other-${run}.example` })).status === 400, "a domain the server doesn't serve is refused");
check((await api("POST", "/api/mail/addresses", su, { address: `postmaster@${DOMAIN}` })).status === 200, "a superuser may take a reserved name");

// delete frees the slot and the name
const del = await api("DELETE", `/api/mail/addresses/${a1.data.id}`, alice);
check(del.status === 204, "alice deletes her mailbox");
check((await api("POST", "/api/mail/addresses", carol, { address: `alice.${run}@${DOMAIN}` })).status === 200, "the freed name can be taken by another user");
check((await api("POST", "/api/mail/addresses", alice, { address: `alice.new.${run}@${DOMAIN}` })).status === 200, "alice can create a new one");

// AI (MCP) path: create, send to another mailbox on this server, read
const m = await mcp(carol, "mail_address", { action: "list" });
check(JSON.stringify(m).includes(`alice.${run}@${DOMAIN}`), "MCP mail_address lists the mailbox", JSON.stringify(m).slice(0, 200));
const m2 = await mcp(carol, "mail_address", { action: "create", address: `carol2.${run}@${DOMAIN}` });
check(m2?.isError === true, "MCP: the limit applies to the AI too", JSON.stringify(m2).slice(0, 200));
const snd = await mcp(carol, "mail_send", { from: `alice.${run}@${DOMAIN}`, to: [`alice.new.${run}@${DOMAIN}`], subject: "hello " + run, text: "from an AI" });
check(snd && !snd.isError, "MCP mail_send sends to a mailbox of this server", JSON.stringify(snd).slice(0, 200));
await new Promise((r) => setTimeout(r, 1000));
const inbox = await mcp(alice, "mail_messages", { action: "list", folder: "inbox" });
check(JSON.stringify(inbox).includes("hello " + run), "the other user receives it", JSON.stringify(inbox).slice(0, 300));
check(!JSON.stringify(await mcp(bob, "mail_messages", { action: "list", folder: "inbox" })).includes("hello " + run), "another user can't see it");

// cleanup
for (const t of [alice, bob, carol]) for (const a of (await api("GET", "/api/mail/addresses", t)).data.items) await api("DELETE", `/api/mail/addresses/${a.id}`, t);
console.log(`\n${pass} passed, ${fail} failed`);
process.exit(fail ? 1 : 0);
