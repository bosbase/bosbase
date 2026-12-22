#!/usr/bin/env node
// Chat request check: a user who asks for approval can only be reached after a request was accepted.
//   BASE=http://127.0.0.1:8099 node requests.mjs      (creates its own users; the server needs no special setting)
import { BosBaseIM } from "../bosbase-im.js";

const BASE = (process.env.BASE || "http://127.0.0.1:8099").replace(/\/+$/, ""), PASSWORD = "Passw0rd!234";
let pass = 0, fail = 0;
const check = (ok, what, extra = "") => { ok ? pass++ : fail++; console.log(`${ok ? "PASS" : "FAIL"}  ${what}${!ok && extra ? "  " + extra : ""}`); };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const run = Math.random().toString(36).slice(2, 8);
const code = async (p) => { try { await p; return 200; } catch (e) { return e.status || 0; } };
const errBody = async (p) => { try { await p; return null; } catch (e) { return e.body || e; } };
const mail = (n) => `${n}-${run}@example.com`;
async function make(n) {
  const r = await fetch(`${BASE}/api/collections/users/records`, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ email: mail(n), password: PASSWORD, passwordConfirm: PASSWORD, name: n }) });
  if (!r.ok) throw new Error("create " + n + ": " + (await r.text()));
  return BosBaseIM.login(BASE, mail(n), PASSWORD);
}
const [alice, bob, carol, dave, erin] = await Promise.all(["alice", "bob", "carol", "dave", "erin"].map(make));

// settings
check((await bob.chatSettings()).chatApproval === false && (await bob.chatSettings()).default === true, "the default is no approval");
check((await bob.setChatApproval(true)).chatApproval === true && (await bob.chatSettings()).default === false, "bob asks for approval");

// no approval needed: a direct chat (and the request route opens it at once)
check((await alice.open(carol.user)).kind === "direct", "a user without the setting can be chatted with directly");
const open = await alice.requestChat(mail("carol"));
check(open.status === "open" && open.conversation?.id, "a request to a user without approval opens the chat", JSON.stringify(open));

// approval needed
const blocked = await errBody(alice.open(bob.user));
check(blocked?.status === 403 && blocked.data?.approval?.code === "approval_required", "opening a chat with bob needs a request (403, approval_required)", JSON.stringify(blocked));
check((await code(alice.send({ peer: bob.user, body: "hi" }).promise)) === 403, "sending to bob without a request is refused");
check((await code(alice.createGroup("g-" + run, [bob.user]))) === 403, "a group can't be made with bob without a request");

let seen = null; bob.on("chat_request", (e) => { seen = e; }); bob.connect();
await sleep(500);
const sent = await alice.requestChat(mail("bob"), "Hi, I am Alice from the forum");
check(sent.status === "pending" && sent.request?.direction === "outgoing" && sent.request.name === "bob", "alice sends a request by e-mail", JSON.stringify(sent));
await sleep(500);
check(seen?.request?.direction === "incoming" && seen.request.user === alice.user && seen.request.note.includes("forum"), "bob gets the request in realtime", JSON.stringify(seen));
check(!JSON.stringify(sent).includes(mail("bob")) && !JSON.stringify(seen).includes(mail("alice")), "no e-mail address is shown");
const again = await alice.requestChat(mail("bob"), "again");
check(again.status === "pending" && again.request.id === sent.request.id, "repeating a request changes nothing");
const incoming = await bob.chatRequests({ direction: "incoming", status: "pending" });
check(incoming.length === 1 && incoming[0].id === sent.request.id, "bob lists the pending request");
check((await alice.chatRequests({ direction: "outgoing" })).length >= 1 && (await alice.chatRequests({ direction: "incoming" })).length === 0, "alice lists the request she sent");
check((await code(alice.acceptChatRequest(sent.request.id))) === 404, "the sender can't accept her own request");

let accepted = null; alice.on("chat_request_accepted", (e) => { accepted = e; }); alice.connect();
await sleep(500);
const acc = await bob.acceptChatRequest(sent.request.id);
check(acc.status === "accepted" && acc.conversation?.id, "bob accepts: the chat is ready");
await sleep(500);
check(accepted?.conversation?.id === acc.conversation.id, "alice is told in realtime", JSON.stringify(accepted));
const m = await alice.send({ peer: bob.user, body: "hello bob" }).promise;
check(m.id && (await bob.messages(acc.conversation.id)).some((x) => x.body === "hello bob"), "alice can write to bob now");
check((await alice.open(bob.user)).id === acc.conversation.id, "opening the chat works for alice");
check((await bob.open(alice.user)).id === acc.conversation.id, "and for bob");
check((await alice.createGroup("g2-" + run, [bob.user])).id, "bob can be added to a group by alice now");

// decline: invisible to the sender, and the recipient can change their mind
const r2 = await carol.requestChat(mail("bob"), "carol here");
const d = await bob.declineChatRequest(r2.request.id);
check(d.status === "declined", "bob declines carol");
const co = (await carol.chatRequests({ direction: "outgoing" })).find((r) => r.id === r2.request.id);
check(co?.status === "pending", "carol still sees pending (a refusal is not shown)");
check((await carol.requestChat(mail("bob"))).status === "pending" && (await bob.chatRequests({ direction: "incoming", status: "pending" })).length === 0, "carol can't make bob see the request again");
check((await code(carol.open(bob.user))) === 403, "carol can't chat");
check((await bob.chatRequests({ direction: "incoming", status: "declined" })).length === 1, "bob still finds the declined request");
check((await bob.acceptChatRequest(r2.request.id)).status === "accepted" && (await code(carol.open(bob.user))) === 200, "bob accepts it later");

// cancel
const r3 = await dave.requestChat(mail("bob"));
check((await code(dave.cancelChatRequest(r3.request.id))) === 200, "dave withdraws");
check((await bob.chatRequests({ direction: "incoming", status: "pending" })).length === 0, "the withdrawn request is gone");
check((await code(dave.cancelChatRequest(r3.request.id))) === 404, "withdrawing twice is a 404");

// both ask: the second request accepts the first
await erin.setChatApproval(true);
await dave.setChatApproval(true);
const e1 = await erin.requestChat(mail("dave"));
const e2 = await dave.requestChat(mail("erin"));
check(e1.status === "pending" && e2.status === "accepted" && e2.conversation?.id, "when both ask, the chat opens", JSON.stringify(e2));

// unknown e-mail looks like any request; limits; blocks
const unk = await alice.requestChat(`nobody-${run}@example.com`);
check(unk.status === "pending" && !unk.request, "an unknown e-mail gives the same answer (no probing)");
check((await code(alice.requestChat("not-a-user-id"))) === 404, "an unknown id is a 404");
check((await code(alice.requestChat(alice.user))) === 400, "no request to yourself");
check((await code(alice.requestChat(mail("bob"), "x".repeat(201)))) === 400, "a long note is refused");
await bob.api("PUT", `/api/im/blocks/${erin.user}`, {});
const blockedReq = await erin.requestChat(mail("bob"));
check(blockedReq.status === "open" || blockedReq.status === "pending", "a blocked sender gets an answer without error");
check((await bob.chatRequests({ direction: "incoming" })).every((r) => r.user !== erin.user), "a blocked sender's request never reaches bob");

// the user's choice wins over the default; switching approval off opens the door
await bob.api("DELETE", `/api/im/blocks/${erin.user}`);
check((await bob.setChatApproval(false)).chatApproval === false && (await code(erin.open(bob.user))) !== 403, "bob unblocks erin and switches approval off: strangers can chat again");
check((await bob.setChatApproval(null)).default === true, "bob can go back to the server default");

// MCP tool
const mcp = async (tok, name, args) => { const r = await fetch(BASE + "/api/mcp", { method: "POST", headers: { "Content-Type": "application/json", Authorization: tok }, body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: args } }) }); const j = await r.json(); return j.result?.structuredContent ?? JSON.parse(j.result?.content?.[0]?.text || "null"); };
await dave.setChatApproval(true);
const mr = await mcp(alice.token, "im_requests", { action: "send", user: mail("dave"), note: "via mcp" });
check(mr?.status === "pending", "MCP im_requests sends a request", JSON.stringify(mr));
const ml = await mcp(dave.token, "im_requests", { action: "list", direction: "incoming", status: "pending" });
check(ml?.items?.length === 1, "MCP lists it", JSON.stringify(ml));
const ma = await mcp(dave.token, "im_requests", { action: "accept", id: ml.items[0].id });
check(ma?.status === "accepted", "MCP accepts it", JSON.stringify(ma));
const ms = await mcp(dave.token, "im_requests", { action: "settings", chatApproval: false });
check(ms?.chatApproval === false, "MCP changes the setting", JSON.stringify(ms));

console.log(`\n${pass} passed, ${fail} failed`);
alice.close?.(); bob.close?.();
process.exit(fail ? 1 : 0);
