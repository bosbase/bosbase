#!/usr/bin/env node
// Task queue under failures: many tasks, many workers that crash at random (they keep the claim and say nothing) or
// report too late. Every task must be completed, and exactly one completion of each may be accepted.
//
//   IM_TASKS_PER_MINUTE=1000000 IM_TASKS_PER_WORKER=1000 IM_TASKS_RUNNING_PER_POSTER=100000   (server settings)
//   BASE=http://127.0.0.1:8099 ADMIN_EMAIL=... ADMIN_PASSWORD=... TASKS=10000 WORKERS=500 node tasks-load.mjs
// With RESTART="docker restart my-server" the server is restarted in the middle.
import { exec } from "node:child_process";
const BASE = (process.env.BASE || "http://127.0.0.1:8099").replace(/\/+$/, "");
const ADMIN = process.env.ADMIN_EMAIL || "root@test.local", ADMIN_PASSWORD = process.env.ADMIN_PASSWORD || "Passw0rd!234";
const TASKS = Number(process.env.TASKS || 10000), WORKERS = Number(process.env.WORKERS || 500), USERS = 50;
const CRASH = Number(process.env.CRASH ?? 0.03), LATE = Number(process.env.LATE ?? 0.005);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
async function api(method, path, token, body) {
    const r = await fetch(BASE + path, { method, signal: AbortSignal.timeout(90000), headers: { "Content-Type": "application/json", ...(token ? { Authorization: token } : {}) }, body: body ? JSON.stringify(body) : undefined });
    const t = await r.text();
    let data = null; try { data = JSON.parse(t); } catch {}
    return { status: r.status, data };
}
const su = (await api("POST", "/api/collections/_superusers/auth-with-password", null, { identity: ADMIN, password: ADMIN_PASSWORD })).data.token;
const run = Date.now().toString(36);
const users = await Promise.all(Array.from({ length: USERS }, async (_, i) => {
    const email = `t${i}-${run}@load.test`;
    const c = await api("POST", "/api/collections/users/records", su, { email, password: "Passw0rd!234", passwordConfirm: "Passw0rd!234", name: "t" + i });
    const a = await api("POST", "/api/collections/users/auth-with-password", null, { identity: email, password: "Passw0rd!234" });
    return { id: c.data.id, token: a.data.token };
}));
const poster = users[0];
const group = (await api("POST", "/api/im/groups", poster.token, { name: "load-" + run, members: users.slice(1).map((u) => u.id) })).data.id;
const skill = "load-" + run;

let t = Date.now(), next = 0;
await Promise.all(Array.from({ length: 50 }, async () => {
    while (next < TASKS) {
        const i = next++;
        // the clientId makes the retry of a lost answer safe
        for (;;) {
            const r = await api("POST", "/api/im/tasks", poster.token, { conversation: group, skill, title: "job " + i, input: { i }, clientId: "j" + i, lease: Number(process.env.LEASE || 5), maxAttempts: 100, retryDelay: 0, quiet: !!process.env.QUIET }).catch(() => ({ status: 0 }));
            if (r.status === 200) break;
            if (r.status !== 0 && r.status !== 503) throw new Error("post " + r.status + " " + JSON.stringify(r.data));
            await sleep(500);
        }
    }
}));
console.log(`posted ${TASKS} tasks in ${((Date.now() - t) / 1000).toFixed(1)}s`);

const accepted = new Map(); // task -> the claims whose completion the server accepted
const stats = { claims: 0, crashes: 0, late: 0, lateRefused: 0, lateAccepted: 0, stale: 0, errors: 0 };
let running = true;
async function worker(u) {
    while (running) {
        try {
            const c = (await api("POST", "/api/im/tasks/claim", u.token, { skills: [skill], wait: 5 })).data;
            if (!c?.task) continue;
            stats.claims++;
            const dice = Math.random();
            if (dice < CRASH) { stats.crashes++; await sleep(1000); continue; } // says nothing: the lease expires
            const late = dice < CRASH + LATE;
            if (late) { stats.late++; await sleep((Number(process.env.LEASE || 5) + 3) * 1000); } else await sleep(Math.random() * 30);
            let r;
            for (let i = 0; i < 20; i++) { // a lost answer is asked again with the same claim
                r = await api("POST", `/api/im/tasks/${c.task.id}/complete`, u.token, { claim: c.claim, result: { by: c.claim } }).catch(() => ({ status: 0 }));
                if (r.status !== 0 && r.status !== 503) break;
                await sleep(500);
            }
            if (r.status === 200) {
                if (late) stats.lateAccepted++;
                if (!accepted.has(c.task.id)) accepted.set(c.task.id, new Set());
                accepted.get(c.task.id).add(c.claim);
            } else if (r.status === 409) { late ? stats.lateRefused++ : stats.stale++; }
            else stats.errors++;
        } catch { stats.errors++; await sleep(500); }
    }
}
t = Date.now();
const all = Array.from({ length: WORKERS }, (_, i) => worker(users[i % USERS]));
let restarted = false, last = 0, quiet = 0;
while (accepted.size < TASKS) {
    await sleep(2000);
    if (process.env.RESTART && !restarted && accepted.size > TASKS / 3) { restarted = true; console.log("restarting the server at", accepted.size); exec(process.env.RESTART); }
    quiet = accepted.size === last ? quiet + 2 : 0;
    last = accepted.size;
    if (quiet > 90) break;
}
const seconds = (Date.now() - t) / 1000;
await sleep(10000); // the late reports
running = false;
await Promise.all(all);

let done = 0, more = 0, other = 0;
for (const state of ["completed", "failed", "canceled", "submitted", "working"]) {
    const items = (await api("GET", `/api/im/tasks?conversation=${group}&state=${state}&limit=200`, poster.token)).data.items;
    console.log(`  ${state}: ${items.length}${items.length === 200 ? "+" : ""}`);
}
// every accepted completion is the recorded one
const ids = [...accepted.keys()];
let n = 0;
await Promise.all(Array.from({ length: 50 }, async () => {
    while (n < ids.length) {
        const id = ids[n++], task = (await api("GET", `/api/im/tasks/${id}`, poster.token)).data;
        if (task.state === "completed" && accepted.get(id).has(task.result.by)) done++;
        else other++;
        if (accepted.get(id).size > 1) more++;
    }
}));
console.log(`completed ${done}/${TASKS} in ${seconds.toFixed(1)}s, ${Math.round(done / seconds)}/s`, JSON.stringify(stats));
console.log(`tasks with two accepted completions: ${more}, accepted but not recorded: ${other}, late reports accepted: ${stats.lateAccepted}`);
for (const u of users) await api("DELETE", `/api/collections/users/records/${u.id}`, su);
process.exit(done === TASKS && more === 0 && other === 0 && stats.lateAccepted === 0 ? 0 : 1);
