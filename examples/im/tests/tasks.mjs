#!/usr/bin/env node
// Task queue check: post, claim, heartbeat, fencing, retries, leases, cancel, questions, sub-tasks, keys, permissions
// and the MCP tool.
//
//   BASE=http://127.0.0.1:8099 ADMIN_EMAIL=... ADMIN_PASSWORD=... node tasks.mjs     (creates its own users, then deletes them)
const BASE = (process.env.BASE || "http://127.0.0.1:8099").replace(/\/+$/, "");
const ADMIN = process.env.ADMIN_EMAIL || "root@test.local", ADMIN_PASSWORD = process.env.ADMIN_PASSWORD || "Passw0rd!234";
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
let passed = 0, failed = 0;
function check(ok, name, info = "") { ok ? passed++ : failed++; console.log(`${ok ? "PASS" : "FAIL"}  ${name}${ok ? "" : "  " + info}`); }
async function api(method, path, token, body) {
    const r = await fetch(BASE + path, { method, headers: { "Content-Type": "application/json", ...(token ? { Authorization: token } : {}) }, body: body ? JSON.stringify(body) : undefined });
    const t = await r.text();
    let data = null; try { data = JSON.parse(t); } catch {}
    return { status: r.status, data };
}
const su = (await api("POST", "/api/collections/_superusers/auth-with-password", null, { identity: ADMIN, password: ADMIN_PASSWORD })).data.token;
const run = Date.now().toString(36);
async function user(name) {
    const email = `${name}-${run}@tasks.test`;
    const c = await api("POST", "/api/collections/users/records", su, { email, password: "Passw0rd!234", passwordConfirm: "Passw0rd!234", name });
    const a = await api("POST", "/api/collections/users/auth-with-password", null, { identity: email, password: "Passw0rd!234" });
    return { id: c.data.id, token: a.data.token };
}
const [boss, w1, w2, eve] = [await user("boss"), await user("w1"), await user("w2"), await user("eve")];
const post = (u, body) => api("POST", "/api/im/tasks", u.token, body);
const claim = async (u, skills, wait = 0, conversation) => (await api("POST", "/api/im/tasks/claim", u.token, { skills, wait, conversation })).data;
const act = (u, id, action, body = {}) => api("POST", `/api/im/tasks/${id}/${action}`, u.token, body);
const get = async (u, id, wait = 0) => (await api("GET", `/api/im/tasks/${id}${wait ? "?wait=" + wait : ""}`, u.token)).data;

try {
    const group = (await api("POST", "/api/im/groups", boss.token, { name: "tasks-" + run, members: [w1.id, w2.id] })).data.id;
    const skill = "review-" + run;
    const base = { conversation: group, skill, title: "Review PR 42", input: { pr: 42 }, retryDelay: 0 };

    let r = await post(boss, { ...base, clientId: "a" });
    const id = r.data.id;
    check(r.status === 200 && r.data.state === "submitted" && r.data.input.pr === 42, "a member posts a task", JSON.stringify(r));
    check((await post(boss, { ...base, clientId: "a" })).data.id === id, "posting again with the same clientId adds nothing");
    const msgs = (await api("GET", `/api/im/conversations/${group}/messages`, w1.token)).data.items;
    check(msgs.some((m) => m.kind === "system" && m.metadata?.task?.id === id), "the conversation shows the task", JSON.stringify(msgs));
    check((await post(eve, base)).status === 404, "a stranger can't post");
    check((await claim(eve, [skill])).task == null, "a stranger claims nothing");
    check((await api("GET", `/api/im/tasks/${id}`, eve.token)).status === 404, "a stranger can't read the task");
    check((await claim(w1, ["cooking-" + run])).task == null, "another skill gets nothing");

    let c = await claim(w1, [skill]);
    check(c.task?.id === id && c.claim && c.task.attempt === 1 && c.task.state === "working", "a worker claims it", JSON.stringify(c));
    check((await claim(w2, [skill])).task == null, "nobody else gets it");
    check(!JSON.stringify(await get(boss, id)).includes(c.claim), "the claim token is not shown to others");
    check((await act(w2, id, "complete", { claim: c.claim })).status === 409, "another user can't use the token");
    r = await act(w1, id, "heartbeat", { claim: c.claim, progress: { files: 3 } });
    check(r.status === 200 && r.data.cancel === false && r.data.leaseUntil, "heartbeat renews the lease", JSON.stringify(r));

    r = await act(w1, id, "fail", { claim: c.claim, error: "network" });
    check(r.data.state === "submitted", "a failed attempt is queued again", JSON.stringify(r));
    check((await act(w1, id, "fail", { claim: c.claim, error: "network" })).status === 200, "repeating the fail changes nothing");
    const c2 = await claim(w2, [skill], 5);
    check(c2.task?.id === id && c2.task.attempt === 2 && c2.task.progress?.files === 3, "the next attempt gets the progress", JSON.stringify(c2));
    check((await act(w1, id, "complete", { claim: c.claim, result: { stale: true } })).status === 409, "a result of an old claim is refused");

    const waiting = get(boss, id, 20);
    await sleep(500);
    let t = Date.now();
    r = await act(w2, id, "complete", { claim: c2.claim, result: { ok: true } });
    check(r.data.state === "completed", "the task is completed", JSON.stringify(r));
    const done = await waiting;
    check(done.state === "completed" && done.result.ok === true && Date.now() - t < 3000, "the poster waiting for it gets the result", JSON.stringify(done));
    check((await act(w2, id, "complete", { claim: c2.claim, result: { ok: true } })).status === 200, "repeating the complete changes nothing");
    check((await act(boss, id, "cancel")).status === 409, "a finished task can't be canceled");

    // a claim waits for work
    const later = claim(w1, [skill], 20);
    await sleep(700);
    t = Date.now();
    const id2 = (await post(boss, { ...base, title: "wake" })).data.id;
    c = await later;
    check(c.task?.id === id2 && Date.now() - t < 1500, "a waiting claim gets a new task at once", JSON.stringify(c));

    // cancel
    await act(boss, id2, "cancel");
    r = await act(w1, id2, "heartbeat", { claim: c.claim });
    check(r.data.cancel === true, "the worker learns about the cancel from the heartbeat", JSON.stringify(r));
    check((await act(w1, id2, "complete", { claim: c.claim })).status === 409, "a canceled task stays canceled");
    check((await act(w2, id2, "cancel")).status === 403, "only the poster or an admin cancels");

    // lease and attempts
    const id3 = (await post(boss, { ...base, title: "crash", lease: 5, maxAttempts: 2 })).data.id;
    c = await claim(w1, [skill]);
    t = Date.now();
    const again = await claim(w2, [skill], 20);
    check(again.task?.id === id3 && again.task.attempt === 2 && Date.now() - t > 3000, "the task of a silent worker goes to another one", JSON.stringify(again));
    check((await act(w1, id3, "heartbeat", { claim: c.claim })).status === 409, "the old worker is told to stop");
    await act(w2, id3, "fail", { claim: again.claim, error: "broken" });
    check((await get(boss, id3)).state === "failed", "after maxAttempts the task is failed");
    let list = (await api("GET", `/api/im/tasks?conversation=${group}&state=failed`, boss.token)).data.items;
    check(list.length === 1 && list[0].error === "broken", "failed tasks are listed", JSON.stringify(list));
    r = await act(boss, id3, "redrive");
    check(r.data.state === "submitted" && r.data.attempt === 0, "a failed task can be redriven", JSON.stringify(r));
    c = await claim(w1, [skill]);
    await act(w1, id3, "complete", { claim: c.claim });

    // deadline
    const id4 = (await post(boss, { ...base, title: "urgent", deadline: 2, delay: 60 })).data.id;
    check((await get(boss, id4, 10)).state === "failed", "a task past its deadline fails");

    // question to the poster
    const id5 = (await post(boss, { ...base, title: "ask" })).data.id;
    c = await claim(w1, [skill]);
    r = await act(w1, id5, "ask", { claim: c.claim, question: "which branch?", progress: { step: 1 } });
    check(r.data.state === "input-required", "a worker asks a question", JSON.stringify(r));
    check((await claim(w2, [skill])).task == null, "a task waiting for an answer is not claimed");
    await act(boss, id5, "answer", { answer: { branch: "main" } });
    c = await claim(w2, [skill]);
    check(c.task?.id === id5 && c.task.answer?.branch === "main" && c.task.progress?.step === 1 && c.task.attempt === 1, "the answer comes with the next claim", JSON.stringify(c));
    await act(w2, id5, "complete", { claim: c.claim });

    // sub-tasks
    const parent = (await post(boss, { ...base, title: "parent" })).data.id;
    c = await claim(w1, [skill]);
    const kids = [];
    for (const n of [1, 2]) kids.push((await post(w1, { conversation: group, skill: "sub-" + run, title: "part " + n, parent })).data.id);
    check((await post(w2, { ...base, parent })).status === 403, "only the worker of a task adds sub-tasks");
    await act(w1, parent, "await", { claim: c.claim });
    check((await get(boss, parent)).state === "input-required", "the parent waits for its sub-tasks");
    for (const n of [1, 2]) {
        const k = await claim(w2, ["sub-" + run]);
        await act(w2, k.task.id, "complete", { claim: k.claim, result: { n } });
        if (n === 1) check((await get(boss, parent)).state === "input-required", "still waiting after the first");
    }
    c = await claim(w1, [skill], 5);
    check(c.task?.id === parent && c.task.children?.length === 2 && c.task.children.every((k) => k.state === "completed" && k.result), "the parent comes back with the results", JSON.stringify(c));
    await act(w1, parent, "complete", { claim: c.claim });

    // keys: replace and one at a time
    const k1 = (await post(boss, { ...base, title: "build 1", key: "repo", dedupe: "replace" })).data.id;
    r = await post(boss, { ...base, title: "build 2", key: "repo", dedupe: "replace" });
    check(r.data.id === k1 && r.data.title === "build 2", "a queued task of the same key is replaced", JSON.stringify(r));
    await act(boss, k1, "cancel");
    await post(boss, { ...base, title: "s1", key: "db", serialize: true });
    await post(boss, { ...base, title: "s2", key: "db", serialize: true });
    const [a, b] = await Promise.all([claim(w1, [skill]), claim(w2, [skill])]);
    check([a, b].filter((x) => x.task).length === 1, "one task of a serialized key runs at a time", JSON.stringify([a.task?.title, b.task?.title]));
    const [first, other] = a.task ? [a, w1] : [b, w2];
    await act(other, first.task.id, "complete", { claim: first.claim });
    c = await claim(w1, [skill]);
    check(c.task?.title === "s2", "the next one follows", JSON.stringify(c));
    await act(w1, c.task.id, "complete", { claim: c.claim });

    // priority
    await post(boss, { ...base, title: "low", priority: -1 });
    await post(boss, { ...base, title: "high", priority: 5 });
    c = await claim(w1, [skill]);
    check(c.task?.title === "high", "higher priority first", JSON.stringify(c));
    await act(w1, c.task.id, "complete", { claim: c.claim });
    await act(boss, (await claim(w1, [skill])).task.id, "cancel");

    // public channel: subscribers can't work on the tasks
    const ch = (await api("POST", "/api/im/channels", boss.token, { name: "t-" + run, slug: "tasks-" + run, public: true })).data.id;
    await api("POST", `/api/im/channels/tasks-${run}/subscribe`, eve.token, {});
    await post(boss, { conversation: ch, skill: "open-" + run, title: "public" });
    check((await claim(eve, ["open-" + run])).task == null, "a subscriber of a public channel claims nothing");
    check((await post(eve, { conversation: ch, skill, title: "spam" })).status === 403, "and posts nothing");
    check((await claim(boss, ["open-" + run])).task != null, "its owner does");

    // removed member
    await post(boss, { ...base, title: "removed" });
    c = await claim(w2, [skill]);
    await api("DELETE", `/api/im/conversations/${group}/members/${w2.id}`, boss.token);
    check((await act(w2, c.task.id, "complete", { claim: c.claim })).status === 404, "a removed member can't complete");

    // limits of the input
    check((await post(boss, { ...base, skill: "two words" })).status === 400, "a bad skill is refused");
    check((await post(boss, { ...base, input: { x: "y".repeat(20000) } })).status === 400, "a huge input is refused");

    // MCP
    const mcp = async (u, args) => {
        const x = await api("POST", "/api/mcp", u.token, { jsonrpc: "2.0", id: 1, method: "tools/call", params: { name: "im_task", arguments: args } });
        const text = x.data?.result?.content?.[0]?.text;
        let d = null; try { d = JSON.parse(text); } catch {}
        return { error: x.data?.result?.isError, data: d, raw: JSON.stringify(x.data) };
    };
    let m = await mcp(boss, { action: "post", conversation: group, skill: "mcp-" + run, title: "by mcp", input: { a: 1 } });
    check(!m.error && m.data?.state === "submitted", "MCP posts a task", m.raw);
    const c3 = await mcp(w1, { action: "claim", skills: ["mcp-" + run], wait: 5 });
    check(!c3.error && c3.data?.task?.title === "by mcp", "MCP claims it", c3.raw);
    m = await mcp(w1, { action: "complete", id: c3.data.task.id, claim: c3.data.claim, result: { done: true } });
    check(!m.error && m.data?.state === "completed", "MCP completes it", m.raw);
    m = await mcp(boss, { action: "get", id: c3.data.task.id });
    check(!m.error && m.data?.result?.done === true, "MCP reads the result", m.raw);
} finally {
    for (const u of [boss, w1, w2, eve]) await api("DELETE", `/api/collections/users/records/${u.id}`, su);
}
console.log(`\n${passed} passed, ${failed} failed`);
process.exit(failed ? 1 : 0);
