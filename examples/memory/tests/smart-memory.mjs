#!/usr/bin/env node
// Smarter AI memory: typed memories, hybrid (RRF) search, LLM conflict resolution and the user persona.
// A local mock plays the LLM channel and the embedding provider, so no key is needed.
//   MCP_MEMORY_PERSONA_EVERY=3 BOSBASE_ALLOW_PRIVATE_UPSTREAMS=true ./server serve
//   BASE=http://127.0.0.1:8099 SU_EMAIL=... SU_PASSWORD=... node smart-memory.mjs
import http from "node:http";
const BASE = (process.env.BASE || "http://127.0.0.1:8099").replace(/\/+$/, "");
const SU = { identity: process.env.SU_EMAIL || "root@test.local", password: process.env.SU_PASSWORD || "Passw0rd!234" };
const MOCK_PORT = Number(process.env.MOCK_PORT || 9911), PW = "Passw0rd!234", run = Math.random().toString(36).slice(2, 8);
let pass = 0, fail = 0;
const check = (ok, what, extra = "") => { ok ? pass++ : fail++; console.log(`${ok ? "PASS" : "FAIL"}  ${what}${!ok && extra ? "  " + extra : ""}`); };

// ---- mock: /v1/embeddings (bag of words, car = automobile) and /v1/chat/completions (scripted) ----
const SYN = { automobile: "car", vehicle: "car", cars: "car", coffee: "coffee", espresso: "coffee" };
const DIMS = 64;
const embed = (text) => { const v = new Array(DIMS).fill(0); for (const w of text.toLowerCase().match(/[a-z]+/g) || []) { const t = SYN[w] || w; let h = 0; for (const c of t) h = (h * 31 + c.charCodeAt(0)) >>> 0; v[h % DIMS] += 1; } const n = Math.sqrt(v.reduce((a, b) => a + b * b, 0)) || 1; return v.map((x) => x / n); };
const scripts = []; // queued answers of the chat endpoint
let chatCalls = [];
const mock = http.createServer(async (req, res) => {
  let body = ""; for await (const c of req) body += c;
  const j = body ? JSON.parse(body) : {};
  const send = (code, o) => { res.writeHead(code, { "Content-Type": "application/json" }); res.end(JSON.stringify(o)); };
  if (req.url.endsWith("/embeddings")) { const inputs = Array.isArray(j.input) ? j.input : [j.input]; return send(200, { data: inputs.map((t, i) => ({ index: i, embedding: embed(t) })), model: j.model, usage: { prompt_tokens: 1, total_tokens: 1 } }); }
  if (req.url.endsWith("/chat/completions")) {
    const sys = j.messages.find((m) => m.role === "system")?.content || "", usr = j.messages.filter((m) => m.role === "user").pop()?.content || "";
    chatCalls.push({ sys, usr });
    const next = scripts.shift();
    if (!next) return send(500, { error: { message: "no scripted answer" } });
    if (next.fail) return send(next.fail, { error: { message: "scripted failure" } });
    const answer = typeof next.answer === "function" ? next.answer(usr) : next.answer;
    return send(200, { id: "x", model: j.model, choices: [{ index: 0, message: { role: "assistant", content: typeof answer === "string" ? answer : JSON.stringify(answer) }, finish_reason: "stop" }], usage: { prompt_tokens: 1, completion_tokens: 1, total_tokens: 2 } });
  }
  send(404, {});
});
await new Promise((r) => mock.listen(MOCK_PORT, "127.0.0.1", r));

const api = async (method, path, token, body) => {
  const r = await fetch(BASE + path, { method, headers: { "Content-Type": "application/json", ...(token ? { Authorization: token } : {}) }, body: body ? JSON.stringify(body) : undefined });
  let data = null; try { data = await r.json(); } catch { /* none */ }
  return { status: r.status, data };
};
const mcp = async (token, name, args) => { const r = await api("POST", "/api/mcp", token, { jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: args } }); const res = r.data?.result; return res?.isError ? { isError: true, text: res.content?.[0]?.text } : res?.structuredContent ?? res; };
const login = async (coll, identity, password) => (await api("POST", `/api/collections/${coll}/auth-with-password`, null, { identity, password })).data;
const mkUser = async (n) => { const c = await api("POST", "/api/collections/users/records", null, { email: `${n}-${run}@example.com`, password: PW, passwordConfirm: PW, name: n }); const l = await login("users", `${n}-${run}@example.com`, PW); return { id: c.data.id, token: l.token }; };
const mem = (r) => r.items || r.memories || r.results || [];
const ids = (r) => (r.results || []).map((x) => x.id);

const su = (await login("_superusers", SU.identity, SU.password)).token;
const u = await mkUser("mia");
const ep = await api("POST", "/api/embedding/providers", su, { name: "mock-" + run, type: "openai", baseUrl: `http://127.0.0.1:${MOCK_PORT}/v1`, apiKey: "k", model: "mock-embed", dimensions: DIMS, priority: 0, isDefault: true, enabled: true });
check(ep.status === 200, "embedding provider (mock) created", JSON.stringify(ep.data));
const ch = await api("POST", "/api/llm/channels", u.token, { name: "mock-" + run, type: "openai", baseUrl: `http://127.0.0.1:${MOCK_PORT}/v1`, apiKey: "k", models: ["mock-chat"], defaultModel: "mock-chat", isDefault: true });
check(ch.status === 200, "LLM channel (mock) created", JSON.stringify(ch.data));
const P = "p" + run;

// ---- typed memories ----
const bad = await mcp(u.token, "memory_store", { project: P, content: "x", kind: "nonsense" });
check(bad.isError && /kind/.test(bad.text), "an unknown kind is refused", JSON.stringify(bad));
const s1 = await mcp(u.token, "memory_store", { project: P, title: "Coffee A", content: "likes coffee alpha", kind: "persona", priority: 95 });
const s2 = await mcp(u.token, "memory_store", { project: P, title: "Coffee B", content: "likes coffee beta", kind: "persona", priority: 10 });
check(s1.id && s2.id, "memories with kind and priority are stored");
const got = await mcp(u.token, "memory_get", { ids: [s1.id] });
const g1 = mem(got)[0];
check(g1?.metadata?.kind === "persona" && g1?.metadata?.priority === 95, "kind and priority are in the metadata", JSON.stringify(g1?.metadata));
const byKind = await mcp(u.token, "memory_search", { project: P, query: "coffee", kind: "persona", includeShared: false });
check(byKind.count === 2, "search by kind", JSON.stringify(byKind));
check((await mcp(u.token, "memory_search", { project: P, query: "coffee", kind: "instruction", includeShared: false })).count === 0, "search by another kind finds nothing");
check(ids(byKind)[0] === s1.id, "the memory of higher priority ranks first", JSON.stringify(byKind.results?.map((x) => [x.title, x.score])));

// ---- hybrid search ----
const c1 = await mcp(u.token, "memory_store", { project: P, title: "Vehicle", content: "The user drives a red car to work every day" });
const c2 = await mcp(u.token, "memory_store", { project: P, title: "Automobile", content: "The automobile exhibition happens in March" });
const h = await mcp(u.token, "memory_search", { project: P, query: "automobile", includeShared: false });
check(h.mode === "hybrid", "default mode is hybrid when embeddings exist", h.mode);
check(ids(h).includes(c1.id) && ids(h).includes(c2.id), "found by meaning (car) and by keyword (automobile)");
check(ids(h)[0] === c2.id, "found by both rankings ranks first", JSON.stringify(h.results?.map((x) => [x.title, x.score])));
check(h.results.every((x) => x.score > 0 && x.score <= 1.3), "scores are normalised", JSON.stringify(h.results?.map((x) => x.score)));
check((await mcp(u.token, "memory_search", { project: P, query: "automobile", mode: "keyword", includeShared: false })).mode === "keyword", "keyword mode still works");
check((await mcp(u.token, "memory_search", { project: P, query: "automobile", mode: "semantic", includeShared: false })).mode === "semantic", "semantic mode still works");

// ---- extraction: kind, priority, trivial facts dropped, conflict resolution ----
const P2 = "e" + run;
const old1 = await mcp(u.token, "memory_store", { project: P2, content: "The user lives in Berlin", kind: "persona", priority: 70 });
const extractAnswer = { title: "Moving", summary: "The user moved.", facts: [
  { title: "Residence", content: "The user lives in Munich since December 2026", kind: "persona", priority: 80 },
  { title: "Trivial", content: "The user said hello", kind: "fact", priority: 20 },
  { title: "Language", content: "The user wants answers in Chinese from now on", kind: "instruction", priority: -1 },
  { title: "Trip", content: "The user flies to Tokyo on 2026-12-24", kind: "episodic", priority: 75, eventTime: "2026-12-24T09:00:00Z" } ] };
chatCalls = [];
scripts.push({ answer: extractAnswer });
scripts.push({ answer: (usr) => { const m = [...usr.matchAll(/NEW MEMORY (\d+)/g)].map((x) => Number(x[1])); const first = (i) => (usr.split(`NEW MEMORY ${i}:`)[1] || "").match(/id=([A-Za-z0-9_-]+)/)?.[1]; return { decisions: m.map((i) => i === 0 ? { index: 0, action: "update", target_ids: [first(0)], merged_content: "The user lives in Munich (moved from Berlin in December 2026)", merged_kind: "persona", merged_priority: 85 } : { index: i, action: "store" }) }; } });
let ex = await mcp(u.token, "memory_extract", { project: P2, text: "I moved from Berlin to Munich. Answer in Chinese from now on. I fly to Tokyo on the 24th.", persona: false });
check(!ex.isError && ex.saved, "memory_extract saves", JSON.stringify(ex));
check(chatCalls[0]?.sys.includes("Current time:") && /priority/.test(chatCalls[0].sys), "the extraction prompt has the time and the priority rules");
const acts = (ex.facts || []).map((f) => f.action);
check((ex.facts || []).length === 3 && !JSON.stringify(ex.facts).includes("hello"), "the trivial fact (priority 20) is dropped", JSON.stringify(ex.facts));
check(acts.includes("updated") && ex.updated === 1 && ex.created === 2, "the Berlin memory is updated, the others created", JSON.stringify(ex));
const berlin = (await mcp(u.token, "memory_get", { ids: [old1.id] }));
const bm = mem(berlin)[0];
check(/Munich/.test(bm?.content || "") && bm?.metadata?.priority === 85, "the old memory holds the merged text and priority", JSON.stringify(bm));
const all2 = await mcp(u.token, "memory_list", { project: P2, limit: 50 });
const items2 = mem(all2).filter((m) => !m.tags.includes("session"));
check(!items2.some((m) => /lives in Berlin$/.test(m.content)), "no duplicate of the old fact remains");
const ep2 = items2.find((m) => /Tokyo/.test(m.content));
check(ep2?.metadata?.eventTime === "2026-12-24T09:00:00Z" && ep2?.metadata?.kind === "episodic", "episodic memory keeps its event time", JSON.stringify(ep2?.metadata));
const ins = items2.find((m) => /Chinese/.test(m.content));
check(ins?.metadata?.priority === -1 && ins?.metadata?.kind === "instruction", "the strict instruction has priority -1");

// merge of two memories into one
const m1 = await mcp(u.token, "memory_store", { project: P2, content: "The user likes jazz music" });
const m2 = await mcp(u.token, "memory_store", { project: P2, content: "The user plays the piano and likes jazz" });
scripts.push({ answer: { title: "t", summary: "s", facts: [{ title: "Jazz", content: "The user likes jazz and plays the piano", kind: "persona", priority: 60 }] } });
scripts.push({ answer: (usr) => { const ids2 = [...usr.matchAll(/id=([A-Za-z0-9_-]+)/g)].map((x) => x[1]); return { decisions: [{ index: 0, action: "merge", target_ids: ids2.filter((i) => i === m1.id || i === m2.id), merged_content: "The user likes jazz and plays the piano", merged_kind: "persona", merged_priority: 70 }] }; } });
ex = await mcp(u.token, "memory_extract", { project: P2, text: "I like jazz, I play piano.", persona: false });
check(ex.merged === 1 && ex.facts?.[0]?.action === "merged" && ex.facts[0].mergedFrom?.length === 1, "two memories are merged into one", JSON.stringify(ex));
const left = (await mcp(u.token, "memory_list", { project: P2, limit: 50 }));
check(mem(left).filter((m) => !m.tags.includes("session") && /jazz/i.test(m.content)).length === 1, "only one jazz memory is left");

// skip
scripts.push({ answer: { title: "t", summary: "s", facts: [{ content: "The user likes jazz and plays the piano", kind: "persona", priority: 60 }] } });
scripts.push({ answer: (usr) => ({ decisions: [{ index: 0, action: "skip", target_ids: [usr.match(/id=([A-Za-z0-9_-]+)/)?.[1]] }] }) });
ex = await mcp(u.token, "memory_extract", { project: P2, text: "jazz again", persona: false });
check(ex.unchanged === 1 && ex.created === 0, "a known fact is skipped", JSON.stringify(ex));

// failing resolution falls back to the threshold
scripts.push({ answer: { title: "t", summary: "s", facts: [{ content: "The user likes jazz and plays the piano", kind: "persona", priority: 60 }] } });
scripts.push({ fail: 500 });
scripts.push({ fail: 500 });
ex = await mcp(u.token, "memory_extract", { project: P2, text: "jazz again", persona: false });
check(!ex.isError && /Conflict resolution failed/.test(ex.warning || "") && ex.unchanged === 1, "a failing LLM falls back to the similarity threshold", JSON.stringify(ex));

// resolve:false uses the threshold only (one LLM call)
chatCalls = [];
scripts.push({ answer: { title: "t", summary: "s", facts: [{ content: "The user keeps bees", kind: "persona", priority: 60 }] } });
ex = await mcp(u.token, "memory_extract", { project: P2, text: "bees", resolve: false, persona: false });
check(chatCalls.length === 1 && ex.created === 1, "resolve:false makes no resolution call", JSON.stringify(ex));

// ---- persona ----
const P3 = "q" + run;
const pu = await mkUser("pia");
const ch2 = await api("POST", "/api/llm/channels", pu.token, { name: "mock2-" + run, type: "openai", baseUrl: `http://127.0.0.1:${MOCK_PORT}/v1`, apiKey: "k", models: ["mock-chat"], defaultModel: "mock-chat", isDefault: true });
check(ch2.status === 200, "second user has a channel");
let pg = await mcp(pu.token, "memory_persona", {});
check(pg.exists === false && pg.pending === 0, "no persona yet", JSON.stringify(pg));
check((await mcp(pu.token, "memory_persona", { action: "refresh" })).action === "unchanged", "nothing to refresh without memories");
await mcp(pu.token, "memory_store", { project: P3, content: "The user (Pia) is a nurse in Lyon", kind: "persona", priority: 90 });
await mcp(pu.token, "memory_store", { project: P3, content: "The user prefers short answers", kind: "instruction", priority: 95 });
await mcp(pu.token, "memory_store", { project: P3, content: "Always answer in French", kind: "instruction", priority: -1 });
await mcp(pu.token, "memory_store", { project: P3, content: "The user bought bread today", kind: "episodic", priority: 20 });
pg = await mcp(pu.token, "memory_persona", {});
check(pg.pending === 3, "three memories can change the persona (the trivial one does not)", JSON.stringify(pg));
chatCalls = [];
scripts.push({ answer: { change: "new_rule", reason: "first persona", persona: "## Identity\n- Pia, a nurse in Lyon\n\n## Standing instructions\n- Always answer in French\n- Short answers" } });
let rf = await mcp(pu.token, "memory_persona", { action: "refresh" });
check(rf.action === "created" && rf.change === "new_rule" && /nurse/.test(rf.persona), "the persona is created", JSON.stringify(rf));
check(chatCalls[0]?.usr.includes("CURRENT PERSONA") && chatCalls[0].usr.includes("nurse") && !chatCalls[0].usr.includes("bread"), "the LLM got the important memories only");
pg = await mcp(pu.token, "memory_persona", {});
check(pg.exists && pg.pending === 0 && /French/.test(pg.persona), "get returns the persona, nothing pending");
rf = await mcp(pu.token, "memory_persona", { action: "refresh" });
check(rf.action === "unchanged" && rf.changed === 0, "refresh without changes makes no LLM call", JSON.stringify(rf));

// the briefing
const ctx = await mcp(pu.token, "memory_context", { query: "answer" });
check(/About the user/.test(ctx.briefing) && /nurse/.test(ctx.briefing), "the briefing starts with the persona", ctx.briefing?.slice(0, 200));
check(/Standing instructions/.test(ctx.briefing) && /Always answer in French/.test(ctx.briefing), "strict instructions are in the briefing");
check(!/bread/.test((ctx.briefing.split("Standing instructions of the user")[1] || "").split("\n## ")[0]), "trivial memories are not standing instructions");
check(ctx.instructions?.length >= 1, "instructions are in the structured result");
const dedupe = await mcp(pu.token, "memory_store", { project: "default", content: "Pia, a nurse in Lyon", dedupe: true });
check(dedupe.action === "created" || dedupe.id, "the persona memory is not a dedupe target", JSON.stringify(dedupe));

// a reinforcing change keeps the persona; a conflict rewrites it
await mcp(pu.token, "memory_store", { project: P3, content: "The user works as a nurse", kind: "persona", priority: 85 });
scripts.push({ answer: { change: "reinforcement", reason: "same", persona: "SHOULD NOT BE USED" } });
rf = await mcp(pu.token, "memory_persona", { action: "refresh" });
check(rf.action === "unchanged" && rf.change === "reinforcement" && !/SHOULD/.test(rf.persona), "reinforcement keeps the persona", JSON.stringify(rf));
await mcp(pu.token, "memory_store", { project: P3, content: "The user left nursing and is now a teacher in Paris", kind: "persona", priority: 90 });
scripts.push({ answer: { change: "conflict", reason: "job changed", persona: "## Identity\n- Pia, a teacher in Paris\n\n## Standing instructions\n- Always answer in French" } });
rf = await mcp(pu.token, "memory_persona", { action: "refresh" });
check(rf.action === "updated" && rf.change === "conflict" && /teacher/.test(rf.persona), "a conflict rewrites the persona", JSON.stringify(rf));
check(/teacher/.test((await mcp(pu.token, "memory_persona", {})).persona), "the new persona is stored");

// automatic refresh after memory_extract (MCP_MEMORY_PERSONA_EVERY=3)
scripts.push({ answer: { title: "t", summary: "s", facts: [
  { content: "The user is allergic to peanuts", kind: "persona", priority: 95 },
  { content: "The user prefers tea", kind: "persona", priority: 70 },
  { content: "The user wants code examples in Go", kind: "instruction", priority: 92 } ] } });
scripts.push({ answer: { change: "new_rule", reason: "allergy", persona: "## Identity\n- Pia, a teacher in Paris, allergic to peanuts\n\n## Standing instructions\n- Always answer in French" } });
ex = await mcp(pu.token, "memory_extract", { project: P3, text: "peanuts tea go", resolve: false });
check(ex.persona?.action === "updated" && /peanuts/.test(ex.persona.persona || ""), "memory_extract refreshes the persona after enough changes", JSON.stringify(ex.persona));
chatCalls = [];
scripts.push({ answer: { title: "t", summary: "s", facts: [{ content: "The user owns a cat", kind: "persona", priority: 60 }] } });
ex = await mcp(pu.token, "memory_extract", { project: P3, text: "cat", resolve: false });
check(!ex.persona && chatCalls.length === 1, "a single change does not refresh the persona", JSON.stringify(ex.persona));

// clear and isolation
check((await mcp(pu.token, "memory_persona", { action: "clear" })).deleted === true && (await mcp(pu.token, "memory_persona", {})).exists === false, "the persona can be cleared");
check((await mcp(u.token, "memory_persona", {})).exists === false, "another user has no persona of Pia");
check(!JSON.stringify(await mcp(u.token, "memory_search", { query: "teacher Paris nurse Lyon", includeShared: false })).includes("Pia"), "memories of Pia are private");
check((await mcp(u.token, "memory_persona", { action: "nope" })).isError, "an unknown action is refused");

// cleanup
for (const x of [u, pu]) await api("DELETE", `/api/collections/users/records/${x.id}`, su);
await api("DELETE", `/api/embedding/providers/${ep.data?.id}`, su);
mock.close();
console.log(`\n${pass} passed, ${fail} failed`);
process.exit(fail ? 1 : 0);
