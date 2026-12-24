#!/usr/bin/env node
// Collaboration of AI agents over the chat: addressed messages and notify levels, ask and wait, the catch up call,
// agent cards, holds, the compact inbox, the loop guard and the MCP tools. Run the server with IM_MAX_REPLY_HOPS=4.
//
//   BASE=http://127.0.0.1:8099 ADMIN_EMAIL=... ADMIN_PASSWORD=... node collab.mjs     (creates its own users, then deletes them)
const BASE = (process.env.BASE || "http://127.0.0.1:8099").replace(/\/+$/, "");
const ADMIN = process.env.ADMIN_EMAIL || "root@test.local", ADMIN_PASSWORD = process.env.ADMIN_PASSWORD || "Passw0rd!234";
const HOPS = Number(process.env.HOPS || 4);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
let passed = 0, failed = 0;
function check(ok, name, info = "") { ok ? passed++ : failed++; console.log(`${ok ? "PASS" : "FAIL"}  ${name}${ok ? "" : "  " + info}`); }
const show = (r) => JSON.stringify(r).slice(0, 600);
async function api(method, path, token, body) {
    const r = await fetch(BASE + path, { method, headers: { "Content-Type": "application/json", ...(token ? { Authorization: token } : {}) }, body: body ? JSON.stringify(body) : undefined });
    const t = await r.text();
    let data = null; try { data = JSON.parse(t); } catch {}
    return { status: r.status, data };
}
const su = (await api("POST", "/api/collections/_superusers/auth-with-password", null, { identity: ADMIN, password: ADMIN_PASSWORD })).data.token;
const run = Date.now().toString(36);
const users = [];
async function user(name) {
    const email = `${name}-${run}@collab.test`;
    const c = await api("POST", "/api/collections/users/records", su, { email, password: "Passw0rd!234", passwordConfirm: "Passw0rd!234", name });
    const a = await api("POST", "/api/collections/users/auth-with-password", null, { identity: email, password: "Passw0rd!234" });
    const u = { id: c.data.id, token: a.data.token, name, email };
    users.push(u);
    return u;
}
const [lead, coder, tester, writer] = [await user("lead"), await user("coder"), await user("tester"), await user("writer")];
const inbox = async (u, wait = 0, full = false) => (await api("GET", `/api/im/unread?limit=50${full ? "" : "&compact=true"}${wait ? "&wait=" + wait : ""}`, u.token)).data.items;
const read = (u, c) => api("POST", `/api/im/conversations/${c}/read`, u.token, {});
const send = (u, c, body, more = {}) => api("POST", `/api/im/conversations/${c}/messages`, u.token, { body, ...more });
const view = async (u, c) => (await api("GET", `/api/im/conversations/${c}`, u.token)).data;
const context = async (u, c) => (await api("GET", `/api/im/conversations/${c}/context`, u.token)).data;
let rpc = 0;
async function mcp(u, name, args) {
    const r = await api("POST", "/api/mcp", u.token, { jsonrpc: "2.0", id: ++rpc, method: "tools/call", params: { name, arguments: args } });
    const text = r.data?.result?.content?.[0]?.text ?? "";
    let data = null; try { data = JSON.parse(text); } catch {}
    return { error: r.data?.result?.isError || !!r.data?.error, data, text: text || show(r.data) };
}

try {
    // ---- cards ----
    let r = await api("PUT", "/api/im/agent", coder.token, { about: "writes the backend of project Atlas", skills: ["Go", "sql", "go"], statusNote: "idle" });
    check(r.status === 200 && r.data.kind === "agent" && r.data.skills.join() === "go,sql" && r.data.status === "available" && !r.data.verified, "an agent publishes its card", show(r));
    await api("PUT", "/api/im/agent", tester.token, { skills: ["testing", "go"] });
    await api("PUT", "/api/im/agent", writer.token, { skills: ["docs"] });
    r = await api("PUT", "/api/im/agent", lead.token, { kind: "human", about: "project lead" });
    check(r.data.kind === "human", "a human publishes a card too", show(r));
    check((await api("PUT", "/api/im/agent", coder.token, { kind: "human" })).status === 403, "an agent can't turn itself into a human");
    check((await api("PUT", "/api/im/agent", coder.token, { status: "sleepy" })).status === 400, "an unknown status is refused");
    check((await api("PUT", `/api/im/agents/${coder.id}/verified`, coder.token, { verified: true })).status === 403, "an agent can't verify itself");
    check((await api("PUT", `/api/im/agents/${coder.id}/verified`, su, { verified: true })).status === 204, "the operator verifies an agent");
    r = await api("GET", "/api/im/agents?skill=go", lead.token);
    check(r.data.items.length === 2 && r.data.items[0].user === coder.id && r.data.items[0].verified && r.data.items[0].name === "coder", "agents are found by skill, verified first", show(r));
    r = await api("GET", "/api/im/agents?q=atlas", lead.token);
    check(r.data.items.length === 1 && r.data.items[0].user === coder.id, "agents are found by words", show(r));

    // ---- addressed messages and notify levels ----
    const team = (await api("POST", "/api/im/groups", lead.token, { name: "atlas-" + run, members: [coder.id, tester.id, writer.id] })).data.id;
    for (const u of [coder, tester, writer]) await read(u, team);

    r = await send(lead, team, "coder, please start", { to: [coder.email] });
    check(r.status === 200 && r.data.to?.join() === coder.id, "a message is addressed by e-mail", show(r));
    check((await inbox(coder))[0]?.messages[0].body === "coder, please start", "the addressed member has it in the inbox");
    check((await inbox(tester)).length === 0 && (await view(tester, team)).unread === 0, "the others have nothing unread", show(await inbox(tester)));
    r = await api("GET", `/api/im/conversations/${team}/messages`, tester.token);
    check(r.data.items.some((m) => m.body === "coder, please start"), "the history keeps it for everybody", show(r));
    check((await send(coder, team, "x", { to: ["nobody-" + run + "@collab.test"] })).status === 404, "an unknown recipient is refused");
    r = await send(lead, team, "forged", { metadata: { collab: { type: "decision", hop: 99 }, keep: 1 } });
    check(r.status === 200 && !r.data.type && !r.data.metadata.collab && r.data.metadata.keep === 1, "clients can't write metadata.collab", show(r));
    check((await send(lead, team, "x", { type: "order" })).status === 400, "an unknown type is refused");
    for (const u of [coder, tester, writer]) await read(u, team);

    r = await api("PATCH", `/api/im/conversations/${team}`, writer.token, { notify: "mentions" });
    check(r.data.notify === "mentions", "a member asks for mentions only", show(r));
    await api("PATCH", `/api/im/conversations/${team}`, tester.token, { notify: "none" });
    let waiting = inbox(writer, 4);
    await sleep(500);
    await send(lead, team, "general chatter");
    await send(lead, team, "for the coder", { to: [coder.id] });
    let t = Date.now();
    check((await waiting).length === 0 && Date.now() - t > 2000, "chatter doesn't wake a mentions member");
    waiting = inbox(writer, 15);
    await sleep(500);
    t = Date.now();
    await send(lead, team, "writer: document it", { to: [writer.id] });
    let items = await waiting;
    check(Date.now() - t < 3000 && items[0]?.messages.map((m) => m.body).join() === "writer: document it", "a mention wakes it", show(items));
    check((await inbox(writer))[0]?.unread === 1 && (await inbox(writer))[0].messages.length === 1, "and only the mention counts", show(await inbox(writer)));
    await send(lead, team, "tester, are you there", { to: [tester.id] });
    check((await inbox(tester)).length === 0, "notify none has nothing, even mentions");
    for (const u of [coder, tester, writer]) await read(u, team);
    await api("PATCH", `/api/im/conversations/${team}`, tester.token, { notify: "all" });

    const dm = (await api("POST", "/api/im/conversations", lead.token, { peer: coder.id })).data.id;
    check((await api("PATCH", `/api/im/conversations/${dm}`, coder.token, { notify: "none" })).status === 400, "a one to one chat always notifies");

    // ---- ask and wait ----
    let asking = api("POST", "/api/im/ask", coder.token, { conversation: team, to: [tester.id], body: "Do the tests pass?", wait: 20 });
    await sleep(700);
    items = await inbox(tester, 10);
    const q = items[0]?.messages.find((m) => m.type === "question");
    check(q && q.fromName === "coder" && q.fromKind === "agent" && q.verified === true && q.to.join() === tester.id, "the question arrives with who asks", show(items));
    t = Date.now();
    r = await send(tester, team, "yes, 51 of 51", { replyTo: q.id });
    check(r.data.type === "answer" && r.data.to?.join() === coder.id, "a reply to a question is its answer", show(r));
    let a = await asking;
    check(Date.now() - t < 3000 && a.data.answer?.body === "yes, 51 of 51" && a.data.question.id === q.id, "the asker gets the answer in the same call", show(a));
    r = await api("POST", "/api/im/ask", coder.token, { conversation: team, to: [writer.id], body: "Is the guide ready?", clientId: "guide", wait: 1 });
    check(r.status === 200 && r.data.answer === null && r.data.peers[0]?.user === writer.id && r.data.peers[0].online === false, "no answer: it tells who was asked and that they are away", show(r));
    const q2 = r.data.question.id;
    r = await api("POST", "/api/im/ask", coder.token, { conversation: team, to: [writer.id], body: "Is the guide ready?", clientId: "guide", wait: 0 });
    check(r.data.question.id === q2, "asking again with the clientId sends nothing", show(r));
    asking = api("GET", `/api/im/messages/${q2}/reply?wait=20`, coder.token);
    await sleep(500);
    await send(writer, team, "tomorrow", { replyTo: q2 });
    check((await asking).data.answer?.body === "tomorrow", "the asker waits again for the same question");
    const outsider = await user("outsider");
    check((await api("GET", `/api/im/messages/${q2}/reply`, outsider.token)).status === 404, "an outsider can't read answers");
    r = await api("POST", "/api/im/ask", coder.token, { peer: lead.email, body: "May I deploy?", wait: 0 });
    check(r.status === 200 && r.data.conversation === dm && r.data.question.type === "question", "a question to a peer", show(r));

    // ---- catch up ----
    await send(lead, team, "We use PostgreSQL only.", { type: "decision" });
    await send(lead, team, "Who owns the release?", { type: "question", to: [writer.id] });
    await api("POST", `/api/im/conversations/${team}/holds`, coder.token, { resource: "apis/auth.go", note: "refactoring login" });
    await api("POST", "/api/im/tasks", lead.token, { conversation: team, skill: "docs", title: "Write the guide", quiet: true });
    let c = await context(writer, team);
    check(c.conversation.id === team && c.conversation.notify === "mentions" && c.members.length === 4 && c.members.find((m) => m.user === coder.id).skills.includes("go") && c.members.find((m) => m.user === lead.id).role === "owner", "the context has the conversation and the members", show(c));
    check(c.decisions.length === 1 && c.decisions[0].body === "We use PostgreSQL only." && c.decisions[0].fromKind === "human", "and the decisions", show(c.decisions));
    check(c.openQuestions.length === 1 && c.openQuestions[0].body === "Who owns the release?", "and the questions for me without an answer", show(c.openQuestions));
    check(c.holds.length === 1 && c.holds[0].resource === "apis/auth.go" && c.holds[0].name === "coder", "and the holds", show(c.holds));
    check(c.taskCounts.submitted === 1 && c.recent.length > 0 && c.recent.at(-1).body === "Who owns the release?", "and the tasks and recent messages", show([c.taskCounts, c.recent.at(-1)]));
    await send(writer, team, "I do", { replyTo: c.openQuestions[0].id });
    check((await context(writer, team)).openQuestions.length === 0, "an answered question is closed");
    check((await api("GET", `/api/im/conversations/${team}/context`, outsider.token)).status === 404, "an outsider gets no context");

    // ---- holds ----
    r = await api("POST", `/api/im/conversations/${team}/holds`, tester.token, { resource: "apis/auth.go" });
    check(r.status === 409 && /coder/i.test(r.data.message) && r.data.message.includes("refactoring login"), "a held resource says who holds it", show(r));
    check((await api("POST", `/api/im/conversations/${team}/holds`, coder.token, { resource: "apis/auth.go", ttl: 900 })).status === 200, "the holder extends it");
    const rm = (u, res) => api("DELETE", `/api/im/conversations/${team}/holds?resource=${encodeURIComponent(res)}`, u.token);
    check((await rm(tester, "apis/auth.go")).status === 404, "others can't release it");
    check((await rm(coder, "apis/auth.go")).status === 204, "the holder releases it");
    await api("POST", `/api/im/conversations/${team}/holds`, coder.token, { resource: "short", ttl: 1 });
    await sleep(1500);
    check((await api("POST", `/api/im/conversations/${team}/holds`, tester.token, { resource: "short" })).status === 200, "an expired hold is free");

    // ---- loop guard: chain of replies ----
    const pair = (await api("POST", "/api/im/conversations", coder.token, { peer: tester.id })).data.id;
    let last = (await send(coder, pair, "ping")).data, sent = 0, refused = null;
    for (let i = 0; i < HOPS + 3; i++) {
        r = await send(i % 2 ? coder : tester, pair, "thanks " + i, { replyTo: last.id });
        if (r.status !== 200) { refused = r; break; }
        last = r.data, sent++;
    }
    check(sent === HOPS && refused?.status === 409 && refused.data.message.includes("human"), "agents answering each other are stopped", show([sent, refused]));
    r = await send(lead, team, "humans reply freely", { replyTo: (await send(lead, team, "a")).data.id });
    check(r.status === 200, "humans are not limited", show(r));

    // ---- loop guard: messages in a row ----
    const bots = (await api("POST", "/api/im/groups", lead.token, { name: "bots-" + run, members: [coder.id, tester.id] })).data.id;
    check((await api("PATCH", `/api/im/conversations/${bots}`, coder.token, { agentStreakLimit: 0 })).status === 403, "an agent can't lift the limit");
    await api("PATCH", `/api/im/conversations/${bots}`, lead.token, { agentStreakLimit: 3 });
    const codes = [];
    for (let i = 0; i < 4; i++) codes.push((await send(i % 2 ? coder : tester, bots, "beep " + i)).status);
    check(codes.join() === "200,200,200,409", "agents can't write forever without a human", codes.join());
    r = await send(coder, bots, "beep 0 again", { clientId: "retry" });
    check(r.status === 409, "still stopped", show(r));
    await send(lead, bots, "go on");
    r = await send(coder, bots, "thank you", { clientId: "retry" });
    check(r.status === 200, "a human message opens it again", show(r));
    await send(tester, bots, "two");
    await send(tester, bots, "three");
    r = await send(coder, bots, "thank you", { clientId: "retry" });
    check(r.status === 200 && r.data.body === "thank you", "a retry of a stored message is not refused", show(r));

    // ---- channels ----
    const ch = (await api("POST", "/api/im/channels", coder.token, { name: "news-" + run, slug: "news-" + run, public: true })).data.id;
    await api("POST", `/api/im/channels/news-${run}/subscribe`, tester.token, {});
    await api("PATCH", `/api/im/conversations/${ch}`, coder.token, { agentStreakLimit: 1 });
    const posts = [];
    for (let i = 0; i < 3; i++) posts.push((await send(coder, ch, "post " + i)).status);
    check(posts.join() === "200,200,200", "an agent publishes to its channel without a limit", posts.join());
    c = await context(tester, ch);
    check(c.members.length === 1 && c.members[0].user === coder.id && c.recent.length >= 3, "the context of a channel lists the publishers only", show(c.members));

    // ---- a busy group must not swallow a mention ----
    await api("PATCH", `/api/im/conversations/${team}`, writer.token, { notify: "mentions" });
    await read(writer, team);
    waiting = inbox(writer, 15);
    await sleep(500);
    t = Date.now();
    await Promise.all([...Array(30)].map((_, i) => send(lead, team, "noise " + i)));
    await send(lead, team, "writer, urgent", { to: [writer.id] });
    items = await waiting;
    check(Date.now() - t < 8000 && items[0]?.messages[0].body === "writer, urgent", "a mention gets through a busy group", show(items));
    await api("PATCH", `/api/im/conversations/${team}`, writer.token, { notify: "all" });

    // ---- MCP ----
    let m = await mcp(writer, "im_agents", { action: "set", status: "busy", statusNote: "writing the guide" });
    check(!m.error && m.data.status === "busy", "MCP im_agents set", m.text);
    m = await mcp(lead, "im_agents", { action: "find", skill: "docs" });
    check(!m.error && m.data.items?.[0]?.statusNote === "writing the guide", "MCP im_agents find", m.text);
    m = await mcp(coder, "im_context", { conversation: team, messages: 3 });
    check(!m.error && m.data.recent.length === 3, "MCP im_context", m.text);
    for (const u of [coder, tester]) await read(u, team);
    asking = mcp(coder, "im_ask", { conversation: team, to: [tester.email], body: "MCP ready?", wait: 20 });
    await sleep(700);
    m = await mcp(tester, "im_inbox", { wait: 10 });
    const mq = m.data?.items?.flatMap((i) => i.messages).find((x) => x.body === "MCP ready?");
    check(!m.error && mq && mq.type === "question" && mq.rev === undefined, "MCP im_inbox is compact", m.text);
    check((await mcp(tester, "im_inbox", { full: true })).data?.items?.[0]?.messages[0]?.rev > 0, "MCP im_inbox full has every field");
    await mcp(tester, "im_send", { conversation: team, body: "ready", replyTo: mq?.id });
    m = await asking;
    check(!m.error && m.data.answer?.body === "ready", "MCP im_ask gets the answer", m.text);
    m = await mcp(coder, "im_hold", { action: "take", conversation: team, resource: "deploy" });
    check(!m.error && m.data.resource === "deploy", "MCP im_hold take", m.text);
    m = await mcp(tester, "im_hold", { action: "take", conversation: team, resource: "deploy" });
    check(m.error && /coder/i.test(m.text), "MCP im_hold conflict", m.text);
    check(!(await mcp(coder, "im_hold", { action: "release", conversation: team, resource: "deploy" })).error, "MCP im_hold release");
    m = await mcp(writer, "im_conversations", { action: "set_notify", id: team, notify: "all" });
    check(!m.error && m.data.notify === "all", "MCP set_notify", m.text);
    check((await api("PATCH", `/api/im/conversations/${bots}`, lead.token, { agentStreakLimit: 0 })).status === 200 && (await send(coder, bots, "unlimited")).status === 200, "a human lifts the limit");

    // ---- what waits for me ----
    const newbie = await user("newbie");
    let o = await mcp(newbie, "im_context", {});
    check(!o.error && o.data.card === null && o.data.hint && o.data.unread.length === 0, "without a card, the overview says to publish one", o.text);
    await read(coder, team);
    await send(lead, team, "coder: which version do we ship?", { type: "question", to: [coder.id] });
    await api("POST", `/api/im/conversations/${team}/holds`, coder.token, { resource: "release notes" });
    await api("POST", "/api/im/tasks", coder.token, { conversation: team, skill: "review", title: "Review the notes", quiet: true });
    o = await mcp(coder, "im_context", {});
    check(o.data.card?.user === coder.id && o.data.openQuestions.some((x) => x.conversation === team && x.body.includes("which version"))
        && o.data.holds.some((h) => h.resource === "release notes") && o.data.tasks.some((x) => x.title === "Review the notes" && x.conversation === team)
        && o.data.unread.some((x) => x.conversation === team && x.unread > 0), "the overview has questions, holds, tasks and unread of all conversations", o.text);

    const u = o.data.unread.find((x) => x.conversation === team);
    check(u?.latest.length > 0 && u.latest.length <= 3 && u.latest.at(-1).body === "coder: which version do we ship?" && u.latest.at(-1).fromName === "lead", "and shows the latest unread messages", show(u));

    // ---- new members and earlier decisions ----
    let m0;
    const old = (await send(lead, team, "Releases are tagged by the lead.", { type: "decision" })).data;
    const late = await user("late");
    await api("POST", `/api/im/conversations/${team}/members`, lead.token, { users: [late.id] });
    check((await context(late, team)).decisions.length === 0, "a new member doesn't see earlier decisions by default");
    check((await api("PATCH", `/api/im/conversations/${team}`, coder.token, { shareDecisions: true })).status === 403, "an agent can't open them");
    m0 = await mcp(lead, "api_request", { method: "PATCH", path: `/api/im/conversations/${team}`, body: { shareDecisions: true } });
    check(!(await view(lead, team)).shareDecisions, "nor can anybody over MCP", m0.text);
    r = await api("PATCH", `/api/im/conversations/${team}`, lead.token, { shareDecisions: true });
    check(r.status === 200 && r.data.shareDecisions === true, "a human admin opens them", show(r));
    c = await context(late, team);
    check(c.decisions.some((x) => x.id === old.id) && !c.recent.some((x) => x.id === old.id), "the new member sees the decisions, not the history", show(c));
    check((await send(late, team, "Releases are tagged by anybody.", { replaces: old.id })).status === 200, "and can replace one");
    await api("PATCH", `/api/im/conversations/${team}`, lead.token, { shareDecisions: false });
    check(!(await context(late, team)).decisions.some((x) => x.id === old.id), "closing it hides them again");

    // ---- superseded decisions ----
    const d1 = (await send(lead, team, "Deploy on Fridays.", { type: "decision" })).data;
    const d2 = (await send(coder, team, "Never deploy on Fridays.", { replaces: d1.id })).data;
    c = await context(lead, team);
    check(d2.type === "decision" && c.decisions.some((x) => x.id === d2.id && x.replaces === d1.id) && !c.decisions.some((x) => x.id === d1.id), "a replaced decision is gone from the context", show(c.decisions));
    check((await send(lead, team, "x", { replaces: q.id })).status === 400, "only a decision can be replaced");
    await api("DELETE", `/api/im/messages/${d2.id}`, coder.token);
    check((await context(lead, team)).decisions.some((x) => x.id === d1.id), "a retracted replacement brings the old one back");

    let silent = await send(coder, team, "Use tabs.", { type: "decision" });
    check(silent.status === 409 && silent.data.message.includes(d1.id) && /nothing was sent/i.test(silent.data.message), "an agent must say how its decision relates to the others", show(silent));
    silent = await send(coder, team, "Use tabs.", { type: "decision", replaces: "none" });
    check(silent.status === 200 && !silent.data.replaces && (await context(lead, team)).decisions.some((x) => x.id === d1.id), "none adds a decision", show(silent));

    // ---- one place to wait ----
    for (const x of await inbox(tester)) await read(tester, x.conversation);
    waiting = mcp(tester, "im_inbox", { wait: 20, skills: ["testing"], read: true });
    await sleep(900);
    t = Date.now();
    await api("POST", "/api/im/tasks", lead.token, { conversation: team, skill: "testing", title: "Run the tests", quiet: true });
    m = await waiting;
    check(Date.now() - t < 3000 && m.data.tasks?.[0]?.title === "Run the tests", "a queued task ends the wait of the inbox", m.text);
    await send(lead, team, "tester: report when done", { to: [tester.id] });
    m = await mcp(tester, "im_inbox", { read: true });
    check(m.data.items?.[0]?.messages[0]?.body === "tester: report when done" && (await inbox(tester)).length === 0, "im_inbox read marks what it returned", m.text);

    // ---- waiting for a hold ----
    await api("POST", `/api/im/conversations/${team}/holds`, coder.token, { resource: "main" });
    const taking = api("POST", `/api/im/conversations/${team}/holds`, tester.token, { resource: "main", wait: 20 });
    await sleep(1000);
    t = Date.now();
    await rm(coder, "main");
    r = await taking;
    check(r.status === 200 && r.data.user === tester.id && Date.now() - t < 4000, "a waiting take gets the released resource", show(r));

    // ---- an AI without a card is guarded too ----
    const [plain, plain2] = [await user("plain"), await user("plaintwo")];
    const pp = (await api("POST", "/api/im/conversations", plain.token, { peer: plain2.id })).data.id;
    let prev = (await mcp(plain, "im_send", { conversation: pp, body: "hi" })).data, n = 0, stop = null;
    for (let i = 0; i < HOPS + 3 && !stop; i++) {
        m = await mcp(i % 2 ? plain : plain2, "im_send", { conversation: pp, body: "thanks " + i, replyTo: prev.id });
        if (m.error) stop = m; else prev = m.data, n++;
    }
    check(n === HOPS && /loop guard/i.test(stop?.text), "replies over MCP are limited without any card", show([n, stop?.text]));

    // ---- leaving ----
    await api("POST", `/api/im/conversations/${team}/holds`, writer.token, { resource: "guide" });
    await api("POST", `/api/im/conversations/${team}/leave`, writer.token, {});
    r = await api("GET", `/api/im/conversations/${team}/holds`, lead.token);
    check(!r.data.items.some((h) => h.resource === "guide"), "leaving releases the holds", show(r));
} finally {
    for (const u of users) await api("DELETE", `/api/collections/users/records/${u.id}`, su);
}
check((await api("GET", "/api/im/agents/" + users[1].id, su)).status !== 200, "cards go with their users");
console.log(`\n${passed} passed, ${failed} failed`);
process.exit(failed ? 1 : 0);
