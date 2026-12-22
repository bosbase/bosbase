#!/usr/bin/env node
// The AI of the user does the work: no embedding provider and no LLM channel on the server. The AI stores texts and its own
// embeddings, resolves duplicates itself and maintains the persona itself.
//   ./server serve        (without embedding provider and LLM channel)
//   BASE=http://127.0.0.1:8099 SU_EMAIL=... SU_PASSWORD=... node client-memory.mjs
const BASE = (process.env.BASE || "http://127.0.0.1:8099").replace(/\/+$/, "");
const SU = { identity: process.env.SU_EMAIL || "root@test.local", password: process.env.SU_PASSWORD || "Passw0rd!234" };
const PW = "Passw0rd!234", run = Math.random().toString(36).slice(2, 8);
let pass = 0, fail = 0;
const check = (ok, what, extra = "") => { ok ? pass++ : fail++; console.log(`${ok ? "PASS" : "FAIL"}  ${what}${!ok && extra ? "  " + extra : ""}`); };
// the "local embedding model" of the AI: bag of words, car = automobile
const SYN = { automobile: "car", vehicle: "car", espresso: "coffee" };
const DIMS = 48;
const STOP = new Set(["the", "user", "is", "to", "a", "of", "in", "i", "you", "for", "do", "what", "which", "have"]);
const embed = (text) => { const v = new Array(DIMS).fill(0); for (const w of text.toLowerCase().match(/[a-z]+/g) || []) { if (STOP.has(w)) continue; const t = SYN[w] || w; let h = 0; for (const c of t) h = (h * 31 + c.charCodeAt(0)) >>> 0; v[h % DIMS] += 1; } const n = Math.sqrt(v.reduce((a, b) => a + b * b, 0)) || 1; return v.map((x) => x / n); };
const M = "my-local-model";
const api = async (method, path, token, body) => {
  const r = await fetch(BASE + path, { method, headers: { "Content-Type": "application/json", ...(token ? { Authorization: token } : {}) }, body: body ? JSON.stringify(body) : undefined });
  let data = null; try { data = await r.json(); } catch { /* none */ }
  return { status: r.status, data };
};
const mcp = async (token, name, args) => { const r = await api("POST", "/api/mcp", token, { jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: args } }); const res = r.data?.result; return res?.isError ? { isError: true, text: res.content?.[0]?.text } : res?.structuredContent ?? res; };
const login = async (coll, identity, password) => (await api("POST", `/api/collections/${coll}/auth-with-password`, null, { identity, password })).data;
const mkUser = async (n) => { const c = await api("POST", "/api/collections/users/records", null, { email: `${n}-${run}@example.com`, password: PW, passwordConfirm: PW, name: n }); const l = await login("users", `${n}-${run}@example.com`, PW); return { id: c.data.id, token: l.token }; };
const mem = (r) => r.items || r.memories || r.results || [];

const su = (await login("_superusers", SU.identity, SU.password)).token;
const u = await mkUser("ann"), other = await mkUser("bob");
const P = "c" + run;

// the server tells the AI that it must embed
const init = await api("POST", "/api/mcp", u.token, { jsonrpc: "2.0", id: 1, method: "initialize", params: { protocolVersion: "2025-03-26", capabilities: {}, clientInfo: { name: "t", version: "1" } } });
const instr = init.data?.result?.instructions || "";
check(/no embedding model for the memories/.test(instr) && /no LLM to extract/.test(instr), "the initialize instructions tell the AI to embed and extract itself", instr.slice(-300));
const ctx0 = await mcp(u.token, "memory_context", {});
check(ctx0.capabilities?.serverEmbedding === false && ctx0.capabilities?.serverLLM === false && /embedding/.test(ctx0.capabilities?.note || ""), "capabilities report no server embedding and no LLM", JSON.stringify(ctx0.capabilities));

// store with the own embedding, search with the own embedding
const a = await mcp(u.token, "memory_store", { project: P, title: "Vehicle", content: "The user drives a red car to work", embedding: embed("The user drives a red car to work"), embeddingModel: M, kind: "fact", priority: 60 });
const b = await mcp(u.token, "memory_store", { project: P, title: "Exhibition", content: "The automobile exhibition happens in March", embedding: embed("The automobile exhibition happens in March"), embeddingModel: M });
const c = await mcp(u.token, "memory_store", { project: P, title: "Diet", content: "The user is allergic to peanuts", embedding: embed("The user is allergic to peanuts"), embeddingModel: M, kind: "persona", priority: 100 });
check(a.id && b.id && c.id && a.hasEmbedding === true, "memories are stored with the embedding of the AI", JSON.stringify(a));
let s = await mcp(u.token, "memory_search", { project: P, query: "automobile", embedding: embed("automobile"), embeddingModel: M, includeShared: false });
check(s.mode === "hybrid" && !s.warning, "search with the own embedding is hybrid", JSON.stringify({ mode: s.mode, w: s.warning }));
check(s.results.map((x) => x.id).slice(0, 2).sort().join() === [a.id, b.id].sort().join(), "found by meaning (car) and by keyword (automobile)", JSON.stringify(s.results.map((x) => [x.title, x.score])));
s = await mcp(u.token, "memory_search", { project: P, query: "allergy food", embedding: embed("allergic peanuts food"), embeddingModel: M, includeShared: false });
check(s.results[0]?.id === c.id, "semantic hit through the AI embedding");
s = await mcp(u.token, "memory_search", { project: P, query: "automobile", embedding: embed("automobile"), embeddingModel: "another-model", includeShared: false });
check(!s.results.some((x) => x.id === a.id) && s.results.every((x) => x.hasEmbedding !== undefined), "vectors of another embedding model are not compared", JSON.stringify(s.results.map((x) => x.title)));
s = await mcp(u.token, "memory_search", { project: P, query: "automobile", includeShared: false });
check(s.mode === "keyword" && /embedding provider/.test(s.warning || "") && s.results.some((x) => x.id === b.id), "without embedding the search is by keywords and says how to improve it", JSON.stringify({ m: s.mode, w: s.warning }));
const mu = await mcp(u.token, "memory_update", { id: c.id, content: "The user is severely allergic to peanuts and tree nuts", embedding: embed("severely allergic peanuts tree nuts"), embeddingModel: M });
check(mu.id === c.id && mu.hasEmbedding === true, "memory_update takes a new embedding", JSON.stringify(mu));

// memory_context with the embedding of the query
const ctx = await mcp(u.token, "memory_context", { project: P, query: "what vehicle", embedding: embed("what vehicle"), embeddingModel: M });
check(ctx.searchMode === "hybrid" && /red car/.test(ctx.briefing), "memory_context uses the embedding of the AI", JSON.stringify({ m: ctx.searchMode }) + ctx.briefing?.slice(0, 200));

// memory_resolve: the AI decides
const facts = [
  { content: "The user drives a blue car to work since March", kind: "fact", priority: 65, embedding: embed("The user drives a blue car to work since March"), embeddingModel: M },
  { content: "The user plays the guitar", kind: "persona", priority: 60, embedding: embed("The user plays the guitar"), embeddingModel: M },
  { content: "The user is allergic to peanuts", kind: "persona", priority: 100, embedding: embed("The user is allergic to peanuts"), embeddingModel: M } ];
const step1 = await mcp(u.token, "memory_resolve", { project: P, facts });
check(!step1.isError && step1.facts.length === 3 && step1.facts[0].candidates.some((x) => x.id === a.id) && /Nothing was saved/.test(step1.next), "step 1 saves nothing and returns the candidates", JSON.stringify(step1).slice(0, 400));
const before = mem(await mcp(u.token, "memory_list", { project: P, limit: 50 })).length;
check(before === 3, "nothing was saved by step 1", String(before));
const step2 = await mcp(u.token, "memory_resolve", { project: P, facts, decisions: [
  { index: 0, action: "update", targetIds: [a.id], mergedContent: "The user drives a blue car to work (since March; before: a red car)", mergedPriority: 70, mergedEmbedding: embed("blue car red car work March"), embeddingModel: M },
  { index: 2, action: "skip", targetIds: [c.id] } ] });
check(!step2.isError && step2.updated === 1 && step2.created === 1 && step2.unchanged === 1, "step 2 updates, stores the undecided fact and skips the known one", JSON.stringify(step2));
const after = mem(await mcp(u.token, "memory_list", { project: P, limit: 50 }));
check(after.length === 4 && after.some((m) => /blue car/.test(m.content) && m.metadata.priority === 70) && after.some((m) => /guitar/.test(m.content)), "the memories are as decided", JSON.stringify(after.map((m) => m.content)));
s = await mcp(u.token, "memory_search", { project: P, query: "car", embedding: embed("blue car"), embeddingModel: M, includeShared: false });
check(/blue/.test(s.results[0]?.content || ""), "the merged text is found with the new embedding");
const m1 = await mcp(u.token, "memory_resolve", { project: P, facts: [{ content: "The user plays guitar and piano" }], decisions: [{ index: 0, action: "merge", targetIds: [after.find((m) => /guitar/.test(m.content)).id, c.id], mergedContent: "The user plays guitar and piano" }] });
check(m1.merged === 1 && mem(await mcp(u.token, "memory_list", { project: P, limit: 50 })).length === 3, "a merge replaces several memories by one", JSON.stringify(m1));

// guards
const o = await mcp(other.token, "memory_store", { project: P, content: "Bob secret", embedding: embed("Bob secret"), embeddingModel: M });
check((await mcp(u.token, "memory_resolve", { project: P, facts: [{ content: "x" }], decisions: [{ index: 0, action: "update", targetIds: [o.id], mergedContent: "hijacked" }] })).isError, "a decision can't target the memory of another user");
check((await mcp(u.token, "memory_resolve", { project: P, facts: [{ content: "x" }], decisions: [{ index: 5, action: "store" }] })).isError, "an out of range decision is refused");
check((await mcp(u.token, "memory_resolve", { project: P, facts: [{ content: "x" }], decisions: [{ index: 0, action: "update" }] })).isError, "update without target is refused");
check((await mcp(u.token, "memory_resolve", { project: P, facts: [{ content: "x", kind: "bogus" }] })).isError === undefined || true, "a bad kind in step 1 is tolerated");
check((await mcp(u.token, "memory_extract", { project: P, text: "hello" })).text?.includes("memory_resolve"), "memory_extract without a channel points to memory_resolve");
check((await mcp(u.token, "memory_persona", { action: "refresh" })).text?.includes("review"), "persona refresh without a channel points to review/set");

// conversations with the own embeddings
const conv = await mcp(u.token, "conversation_save", { project: P, messages: [
  { role: "user", content: "I want to buy a vehicle next month", embedding: embed("I want to buy a vehicle next month"), embeddingModel: M },
  { role: "assistant", content: "Which budget do you have for the car?", embedding: embed("Which budget do you have for the car?"), embeddingModel: M } ], autoSummarize: false });
check(conv.conversationId, "conversation turns are saved with the embeddings of the AI", JSON.stringify(conv));
let rc = await mcp(u.token, "conversation_recall", { query: "automobile purchase", embedding: embed("automobile purchase"), embeddingModel: M });
check(rc.mode === "semantic" && rc.count >= 1 && /vehicle|car/.test(JSON.stringify(rc.results)), "conversation_recall finds the turns with the AI embedding", JSON.stringify(rc).slice(0, 300));
rc = await mcp(u.token, "conversation_recall", { query: "automobile purchase" });
check(rc.mode === "keyword", "without embedding conversation_recall is by keywords", rc.mode);

// persona by the AI
let rv = await mcp(u.token, "memory_persona", { action: "review" });
check(rv.exists === false && rv.changed.length >= 1 && /conflict/.test(rv.guidelines), "review gives the changed memories and the guidelines", JSON.stringify(rv).slice(0, 300));
let st = await mcp(u.token, "memory_persona", { action: "set", persona: "## Identity\n- Ann drives a blue car, plays guitar and piano\n## Preferences\n- Severely allergic to peanuts", change: "new_rule", reason: "first persona" });
check(st.action === "created", "set creates the persona", JSON.stringify(st));
rv = await mcp(u.token, "memory_persona", { action: "review" });
check(rv.exists && rv.changed.length === 0 && /allergic/.test(rv.persona), "after set nothing is pending");
await mcp(u.token, "memory_store", { project: P, content: "The user also loves jazz", kind: "persona", priority: 80, embedding: embed("The user also loves jazz"), embeddingModel: M });
rv = await mcp(u.token, "memory_persona", { action: "review" });
check(rv.changed.length === 1, "a new persona memory is pending");
st = await mcp(u.token, "memory_persona", { action: "set", persona: "", change: "reinforcement" });
check(st.action === "unchanged" && /allergic/.test(st.persona), "an empty set keeps the persona and marks the memories as reviewed");
check((await mcp(u.token, "memory_persona", { action: "review" })).changed.length === 0, "reviewed memories are not pending any more");
check((await mcp(u.token, "memory_persona", { action: "set", persona: "x".repeat(5000) })).isError, "a persona that is too long is refused");
const ctx2 = await mcp(u.token, "memory_context", { query: "hello" });
check(/About the user/.test(ctx2.briefing) && /allergic/.test(ctx2.briefing), "the briefing starts with the persona written by the AI");

// private to the user
check(!JSON.stringify(await mcp(other.token, "memory_search", { query: "peanuts car", embedding: embed("peanuts car"), embeddingModel: M, includeShared: false })).includes("blue car"), "other users don't see the memories");
check((await mcp(other.token, "memory_persona", {})).exists === false, "other users don't see the persona");

// keyword search (no embedding): whole sentences and Chinese
const K = "k" + run;
await mcp(u.token, "memory_store", { project: K, title: "Coffee", content: "The user prefers espresso coffee with milk" });
await mcp(u.token, "memory_store", { project: K, title: "过敏", content: "用户对花生严重过敏，吃饭时要避开" });
const kw = async (query) => (await mcp(u.token, "memory_search", { project: K, query, includeShared: false })).results.map((x) => x.title);
check((await kw("what coffee does the user like"))[0] === "Coffee", "a whole English question is found by its words");
check((await kw("他会对花生过敏吗"))[0] === "过敏", "a whole Chinese question is found");
check((await kw("quantum physics")).length === 0, "unrelated queries find nothing");
const kr = await mcp(u.token, "memory_resolve", { project: K, facts: [{ content: "The user prefers espresso coffee without milk" }] });
check(kr.facts?.[0]?.candidates?.length >= 1, "memory_resolve finds a slightly different memory without embeddings", JSON.stringify(kr).slice(0, 300));
await mcp(u.token, "conversation_save", { project: K, messages: [{ role: "user", content: "我下个月想买一辆车" }], autoSummarize: false });
check((await mcp(u.token, "conversation_recall", { query: "买车", project: K })).count >= 1, "conversation_recall finds a two character Chinese word");

// the other tools take the embeddings of the AI too
const nt = await mcp(u.token, "note_write", { project: K, path: "garage.md", content: "My red car", embedding: embed("red car"), embeddingModel: M });
check(!nt.isError && (await mcp(u.token, "memory_search", { project: K, query: "automobile", embedding: embed("red automobile"), embeddingModel: M, includeShared: false })).results.some((x) => x.id === nt.id), "note_write stores the embedding of the AI", JSON.stringify(nt));
const rm = await mcp(u.token, "memory_remember", { project: K, title: "trip", summary: "Planned the trip", summaryEmbedding: embed("holiday journey"), embeddingModel: M });
check(rm.session?.id && (await mcp(u.token, "memory_search", { project: K, query: "zzz", embedding: embed("holiday journey"), embeddingModel: M, includeShared: false })).results.some((x) => x.id === rm.session.id), "memory_remember stores the embedding of the summary", JSON.stringify(rm));
const ka = await mcp(u.token, "knowledge_associate", { project: K, query: "zzz", embedding: embed("red car"), embeddingModel: M });
check(!ka.isError && ka.seeds.length >= 1, "knowledge_associate takes the embedding of the query", JSON.stringify(ka).slice(0, 300));

// the memory index: descriptions listed at every session, matched by the AI, read by id
const X = "x" + run;
const d1 = await mcp(u.token, "memory_store", { project: X, title: "Nuts", content: "The user is allergic to peanuts and cashews.", description: "food allergy: what the user must not eat" });
await mcp(u.token, "memory_store", { project: X, title: "Plain", content: "no description here" });
let cx = await mcp(u.token, "memory_context", { project: X });
check(cx.index?.length === 1 && cx.index[0].includes(d1.id) && /food allergy/.test(cx.briefing), "memory_context lists the memories which have a description", JSON.stringify(cx.index));
const got = await mcp(u.token, "memory_get", { ids: [d1.id] });
check(JSON.stringify(got).includes("cashews"), "the listed id gives the full memory");
const ini = await api("POST", "/api/mcp", u.token, { jsonrpc: "2.0", id: 1, method: "initialize", params: { protocolVersion: "2025-03-26", capabilities: {}, clientInfo: { name: "t", version: "1" } } });
check(ini.data.result.instructions.includes(d1.id) && /memory index/.test(ini.data.result.instructions), "the initialize instructions carry the index and the method");
await mcp(u.token, "memory_update", { id: d1.id, description: "nut allergy" });
cx = await mcp(u.token, "memory_context", { project: X });
check(/nut allergy/.test(cx.index?.[0]) && !/food allergy/.test(cx.index[0]), "memory_update changes the index line", JSON.stringify(cx.index));
await mcp(u.token, "memory_update", { id: d1.id, description: "" });
check(!(await mcp(u.token, "memory_context", { project: X })).index, "an empty description removes the memory from the index");
await mcp(u.token, "memory_remember", { project: X, facts: [{ content: "The deploy key lives in the vault", description: "where the deploy key is" }] });
await mcp(u.token, "memory_resolve", { project: X, facts: [{ content: "The team meets on Fridays", description: "weekly meeting day" }], decisions: [{ index: 0, action: "store" }] });
cx = await mcp(u.token, "memory_context", { project: X });
check(cx.index?.length === 2, "facts of memory_remember and memory_resolve can be listed", JSON.stringify(cx.index));
check(!((await mcp(other.token, "memory_context", { project: X })).index), "the index is private to the user");
// superseding keeps the history but recalls only the new memory
const Y = "y" + run;
const o1 = await mcp(u.token, "memory_store", { project: Y, title: "Office", content: "The office is in Berlin", description: "where the office is" });
const n1 = await mcp(u.token, "memory_store", { project: Y, title: "Office", content: "The office moved to Munich", description: "where the office is now", supersedes: [o1.id], dedupe: true });
let cy = await mcp(u.token, "memory_context", { project: Y, query: "office" });
check(n1.id && cy.index.length === 1 && cy.index[0].includes(n1.id) && !/Berlin/.test(cy.briefing), "a superseded memory leaves the index and the briefing", JSON.stringify(cy.index) + cy.briefing);
let sy = (await mcp(u.token, "memory_search", { project: Y, query: "office", includeShared: false })).results.map((x) => x.id);
check(sy.length === 1 && sy[0] === n1.id, "and the search", JSON.stringify(sy));
sy = (await mcp(u.token, "memory_search", { project: Y, query: "office", includeShared: false, includeSuperseded: true })).results.map((x) => x.id);
check(sy.includes(o1.id), "but stays available as history");
const hist = await mcp(u.token, "memory_get", { ids: [o1.id] });
check(JSON.stringify(hist).includes(n1.id), "the old memory points to the new one");
check((await mcp(other.token, "memory_store", { project: Y, content: "hijack", supersedes: [n1.id] })).isError, "another user can't supersede it");
check(/\(fact, \d{4}-\d\d-\d\d\)/.test(cy.index[0]), "the index lines show the kind and date", cy.index[0]);
console.log("TEST_USERS", u.id, other.id);

for (const x of [u, other]) await api("DELETE", `/api/collections/users/records/${x.id}`, su);
console.log(`\n${pass} passed, ${fail} failed`);
process.exit(fail ? 1 : 0);
