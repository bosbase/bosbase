#!/usr/bin/env node
// Support chat check: a website visitor (a guest account) talks to the AI support agent. A fake OpenAI compatible
// server plays the LLM, so the test needs no key. Start the server with:
//   IM_SUPPORT=true IM_SUPPORT_LLM_URL=http://127.0.0.1:9911 IM_SUPPORT_MODEL=fake-1 IM_SUPPORT_REPLIES_PER_HOUR=8 ./server serve
//   BASE=http://127.0.0.1:8099 node support.mjs
import http from "node:http";

const BASE = (process.env.BASE || "http://127.0.0.1:8099").replace(/\/+$/, ""), LLM_PORT = Number(process.env.LLM_PORT || 9911);
let pass = 0, fail = 0;
const check = (ok, name, extra = "") => { ok ? pass++ : fail++; console.log(`${ok ? "PASS" : "FAIL"}  ${name}${extra && !ok ? "  " + extra : ""}`); };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// the fake LLM: echoes the last question; "boom" makes it fail
const calls = [];
const llm = http.createServer((req, res) => {
  let b = ""; req.on("data", (c) => (b += c)); req.on("end", () => {
    const j = JSON.parse(b); calls.push({ url: req.url, auth: req.headers.authorization, body: j });
    const last = j.messages[j.messages.length - 1].content;
    if (/boom/.test(last)) { res.writeHead(500); return res.end("upstream error"); }
    res.setHeader("Content-Type", "application/json");
    res.end(JSON.stringify({ choices: [{ message: { content: "echo: " + last.replace(/\n/g, " | ") } }] }));
  });
}).listen(LLM_PORT, "127.0.0.1");

async function api(method, path, token, body) {
  const r = await fetch(BASE + path, { method, headers: { "Content-Type": "application/json", ...(token ? { Authorization: token } : {}) }, body: body ? JSON.stringify(body) : undefined });
  let data = null; try { data = await r.json(); } catch { /* none */ }
  return { status: r.status, data };
}
async function waitFor(fn, ms = 8000) { const end = Date.now() + ms; while (Date.now() < end) { const v = await fn(); if (v) return v; await sleep(150); } return null; }
const texts = async (token, conv) => (await api("GET", `/api/im/conversations/${conv}/messages?limit=50`, token)).data.items;

try {
  const s = await api("POST", "/api/im/support/session");
  check((await api("GET", "/api/im/support/status")).status === 200, "the status route tells the website that the chat is on");
  check(s.status === 200 && s.data.token && s.data.conversation && s.data.agent?.id, "a visitor starts a chat without an account", JSON.stringify(s));
  const { token, conversation: conv, agent } = s.data;
  const first = await texts(token, conv);
  check(first.length === 1 && first[0].sender === agent.id && /BosBase/.test(first[0].body), "the agent greets first", JSON.stringify(first));

  const again = await api("POST", "/api/im/support/session", token);
  check(again.status === 200 && again.data.conversation === conv && again.data.user.id === s.data.user.id, "the same token resumes the same chat");
  check((await texts(token, conv)).length === 1, "resuming does not greet twice");

  await api("POST", `/api/im/conversations/${conv}/messages`, token, { body: "How do I install it?", clientId: "q1" });
  const a1 = await waitFor(async () => (await texts(token, conv)).find((m) => m.sender === agent.id && m.body.startsWith("echo: How")));
  check(!!a1, "the AI answers a question", JSON.stringify(await texts(token, conv)));
  const c1 = calls[calls.length - 1];
  check(c1 && c1.url === "/chat/completions" && c1.body.model === "fake-1" && c1.body.messages[0].role === "system" && /BosBase/.test(c1.body.messages[0].content), "the LLM gets the system prompt and the model");
  check(c1 && c1.body.messages.at(-1).role === "user" && c1.body.messages.at(-1).content === "How do I install it?", "the LLM gets the visitor question");

  const before = calls.length;
  await api("POST", `/api/im/conversations/${conv}/messages`, token, { body: "part one", clientId: "q2" });
  await api("POST", `/api/im/conversations/${conv}/messages`, token, { body: "part two", clientId: "q3" });
  const a2 = await waitFor(async () => (await texts(token, conv)).find((m) => m.body.startsWith("echo: part one")));
  await sleep(2500);
  check(!!a2 && a2.body === "echo: part one | part two", "quick messages are answered once, together", a2?.body);
  check(calls.length === before + 1, "one LLM call for the burst", String(calls.length - before));
  const hist = calls[calls.length - 1].body.messages;
  check(hist.some((m) => m.role === "assistant") && hist.filter((m) => m.role === "user").length >= 2, "the conversation history is sent");

  // the visitor is boxed in
  const fb = async (m, p, b) => (await api(m, p, token, b)).status;
  check((await fb("POST", "/api/im/conversations", { peer: agent.id })) === 403, "a visitor cannot open chats");
  check((await fb("POST", "/api/im/groups", { name: "x", members: [agent.id] })) === 403, "a visitor cannot create groups");
  check((await fb("POST", "/api/im/channels", { name: "x" })) === 403, "a visitor cannot create channels");
  check((await fb("POST", "/api/im/send", { peer: agent.id, body: "hi" })) === 403, "a visitor cannot send to a peer");
  check((await fb("GET", "/api/im/push/config")) === 403, "a visitor cannot use push");
  check((await fb("POST", "/api/im/calls", { conversation: conv, media: "audio" })) === 403, "a visitor cannot call");
  check((await fb("GET", "/api/collections/users/records")) === 403, "a visitor token is refused by the records API");
  check((await fb("GET", "/api/llm/v1/models")) === 403, "a visitor token is refused by the LLM relay");
  const other = await api("POST", "/api/im/support/session"); // a second visitor
  check((await fb("GET", `/api/im/conversations/${other.data.conversation}/messages`)) >= 403, "a visitor cannot read another chat");
  const wsCheck = await new Promise((resolve) => {
    const ws = new WebSocket(BASE.replace(/^http/, "ws") + "/api/im/ws?token=" + encodeURIComponent(token));
    ws.onopen = () => ws.send(JSON.stringify({ type: "send", peer: agent.id, body: "x", ref: "r1" }));
    ws.onmessage = (ev) => { const f = JSON.parse(ev.data); if (f.type === "error") { ws.close(); resolve(f.code); } };
    setTimeout(() => resolve("timeout"), 4000);
  });
  check(wsCheck !== "timeout", "the websocket refuses to message a peer", String(wsCheck));

  // the realtime path: the answer arrives on the websocket
  const live = await new Promise((resolve) => {
    const ws = new WebSocket(BASE.replace(/^http/, "ws") + "/api/im/ws?token=" + encodeURIComponent(token));
    ws.onopen = () => setTimeout(() => ws.send(JSON.stringify({ type: "send", conversation: conv, body: "via websocket", clientId: "w1", ref: "w" })), 300);
    ws.onmessage = (ev) => { const f = JSON.parse(ev.data); if (f.type === "message" && f.message.sender === agent.id && /via websocket/.test(f.message.body)) { ws.close(); resolve(true); } };
    setTimeout(() => resolve(false), 8000);
  });
  check(live, "the answer is pushed on the websocket");

  // failure of the LLM
  await api("POST", `/api/im/conversations/${conv}/messages`, token, { body: "boom", clientId: "q9" });
  const err = await waitFor(async () => (await texts(token, conv)).find((m) => m.sender === agent.id && /can't answer right now/.test(m.body)));
  check(!!err, "an LLM failure gives a polite fallback answer");

  // reply budget (IM_SUPPORT_REPLIES_PER_HOUR=8)
  let limited = null;
  for (let i = 0; i < 10 && !limited; i++) {
    await api("POST", `/api/im/conversations/${conv}/messages`, token, { body: "spam " + i, clientId: "s" + i });
    await sleep(1800);
    limited = (await texts(token, conv)).find((m) => /many messages/.test(m.body));
  }
  check(!!limited, "the reply budget of a chat is limited");
} finally { llm.close(); }
console.log(`\n${pass} passed, ${fail} failed`);
process.exit(fail ? 1 : 0);
