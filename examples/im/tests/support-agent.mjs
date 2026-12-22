#!/usr/bin/env node
// Support chat answered by an external AI (any AI that logs in as the agent user), not by a built-in LLM.
// Start the server with: IM_SUPPORT=true IM_SUPPORT_AGENT_PASSWORD='AgentPass123!' ./server serve   (no IM_SUPPORT_LLM_*)
//   BASE=http://127.0.0.1:8099 node support-agent.mjs
import { startSupportAgent } from "../support-agent.mjs";

const BASE = (process.env.BASE || "http://127.0.0.1:8099").replace(/\/+$/, "");
let pass = 0, fail = 0;
const check = (ok, name, extra = "") => { ok ? pass++ : fail++; console.log(`${ok ? "PASS" : "FAIL"}  ${name}${extra && !ok ? "  " + extra : ""}`); };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
async function api(method, path, token, body) {
  const r = await fetch(BASE + path, { method, headers: { "Content-Type": "application/json", ...(token ? { Authorization: token } : {}) }, body: body ? JSON.stringify(body) : undefined });
  const ct = r.headers.get("content-type") || ""; return { status: r.status, ct, data: ct.includes("json") ? await r.json().catch(() => null) : await r.text() };
}
const list = async (t, c) => (await api("GET", `/api/im/conversations/${c}/messages?limit=50`, t)).data.items;
async function waitFor(fn, ms = 10000) { const end = Date.now() + ms; while (Date.now() < end) { const v = await fn(); if (v) return v; await sleep(200); } return null; }

const status = await api("GET", "/api/im/support/status");
check(status.status === 200 && status.data.ai === false, "the server runs without a built-in AI", JSON.stringify(status.data));
const w = await api("GET", "/api/im/support/widget.js");
check(w.status === 200 && w.ct.includes("javascript") && w.data.includes("BosBaseSupport"), "the server serves the embeddable widget");

const s = (await api("POST", "/api/im/support/session", null, { name: "Ada" })).data;
check(s.token && s.ai === false, "a visitor starts a chat", JSON.stringify(s));
await api("POST", `/api/im/conversations/${s.conversation}/messages`, s.token, { body: "Do you ship to Canada?", clientId: "a1" });
await sleep(3000);
check((await list(s.token, s.conversation)).every((m) => m.sender !== s.agent.id || /Hi!/.test(m.body)), "nobody answers by itself without an AI");

const calls = [];
const agent = await startSupportAgent({
  base: BASE, email: "support-agent@support.invalid", password: process.env.AGENT_PASSWORD || "AgentPass123!", notes: "We ship to Canada and the US.",
  answer: async ({ system, turns, prompt }) => { calls.push({ system, turns, prompt }); return "Yes: " + turns.at(-1).content; },
});
const got = await waitFor(async () => (await list(s.token, s.conversation)).find((m) => m.sender === s.agent.id && m.body.startsWith("Yes:")));
check(!!got, "the external AI answers the waiting question", JSON.stringify(await list(s.token, s.conversation)));
check(calls[0] && /We ship to Canada/.test(calls[0].system) && calls[0].turns.at(-1).content === "Do you ship to Canada?", "the AI gets the notes and the question");

await api("POST", `/api/im/conversations/${s.conversation}/messages`, s.token, { body: "And the US?", clientId: "a2" });
const got2 = await waitFor(async () => (await list(s.token, s.conversation)).find((m) => m.body === "Yes: And the US?"));
check(!!got2, "a second question is answered with the history", JSON.stringify(calls.at(-1)?.turns));
check(calls.at(-1).turns.length >= 3, "the history has the earlier turns");

// two visitors do not mix up
const s2 = (await api("POST", "/api/im/support/session")).data;
await api("POST", `/api/im/conversations/${s2.conversation}/messages`, s2.token, { body: "Who are you?", clientId: "b1" });
const got3 = await waitFor(async () => (await list(s2.token, s2.conversation)).find((m) => m.body === "Yes: Who are you?"));
check(!!got3 && (await list(s.token, s.conversation)).every((m) => m.body !== "Yes: Who are you?"), "each visitor gets its own answers");
agent.stop();
console.log(`\n${pass} passed, ${fail} failed`);
process.exit(fail ? 1 : 0);
