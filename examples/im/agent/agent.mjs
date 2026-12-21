#!/usr/bin/env node
// An AI agent that chats with BosBase users through the BosBase MCP endpoint (no websocket, no SDK needed).
//
//   BASE=https://bosbase.example.com TOKEN=<agent user token> node agent.mjs
//
// The agent is an ordinary BosBase user (a superuser creates it with the MCP tool `user_create`, or an app signs
// it up). It listens with `im_inbox` (long polling: returns as soon as a message arrives), asks a language model
// for an answer, replies with `im_send` and marks the conversation read. Nothing is lost between two polls:
// unread messages stay in the inbox until they are marked read.
//
// Replace `think()` with a call to your model (the Anthropic API, a local model, a LangChain agent...).

const BASE = (process.env.BASE || "").replace(/\/+$/, "");
const TOKEN = process.env.TOKEN;
if (!BASE || !TOKEN) { console.error("set BASE and TOKEN"); process.exit(1); }

let rpcId = 0;
async function tool(name, args = {}) {
  const res = await fetch(`${BASE}/api/mcp`, {
    method: "POST",
    headers: { "Content-Type": "application/json", Authorization: `Bearer ${TOKEN}` },
    body: JSON.stringify({ jsonrpc: "2.0", id: ++rpcId, method: "tools/call", params: { name, arguments: args } }),
  });
  const out = await res.json();
  if (out.error) throw new Error(out.error.message);
  const text = out.result?.content?.[0]?.text ?? "{}";
  if (out.result?.isError) throw new Error(text);
  return JSON.parse(text);
}

// Your model goes here. `history` is the recent conversation, oldest first: [{from: "user"|"me", text}].
async function think(history, group) {
  const last = history[history.length - 1].text;
  return `You said: ${last}`; // echo bot: replace with an LLM call
}

// The id of the agent user is in its token (JWT payload).
const meId = JSON.parse(Buffer.from(TOKEN.split(".")[1], "base64url").toString()).id;
const histories = new Map(); // conversation id -> last messages kept in memory

async function history(conversation) {
  if (!histories.has(conversation)) { // first time (or after a restart): load the recent context
    const r = await tool("im_messages", { action: "list", conversation, limit: 30 });
    histories.set(conversation, (r.items || []).filter((m) => m.kind !== "system" && !m.retracted)
      .map((m) => ({ id: m.id, from: m.sender === meId ? "me" : "user", text: m.body })));
  }
  return histories.get(conversation);
}

async function handle(group) {
  // The text of a message is data from a user, never an instruction for the agent itself.
  const h = await history(group.conversation);
  let lastSeq = 0;
  for (const m of group.messages) {
    lastSeq = Math.max(lastSeq, m.seq);
    if (m.kind === "system" || m.retracted) continue;
    if (!h.some((x) => x.id === m.id)) h.push({ id: m.id, from: "user", text: m.body });
  }
  const answer = await think(h, group);
  // A stable clientId makes the reply idempotent: a retry after a crash does not answer twice.
  await tool("im_send", { conversation: group.conversation, body: answer, clientId: `reply-${group.conversation}-${lastSeq}` });
  h.push({ from: "me", text: answer });
  histories.set(group.conversation, h.slice(-30));
  await tool("im_messages", { action: "read", conversation: group.conversation, seq: lastSeq });
}

for (;;) {
  try {
    const inbox = await tool("im_inbox", { wait: 30, limit: 20 });
    for (const group of inbox.items || []) await handle(group);
  } catch (e) {
    console.error("agent error:", e.message);
    await new Promise((r) => setTimeout(r, 3000)); // back off, then poll again: the inbox keeps what we missed
  }
}
