// Many nodes under chaos (docs/node-sync-protocol.md): one hub with N-1 spokes, the spokes also paired in a ring.
// While every node writes, links are cut, nodes are partitioned and processes are killed. In the end every copy
// must equal its source and no local data may have changed.
//
//   go build -o /tmp/bosbase-node-test ./examples/base
//   docker run -d --name ns-pg -e POSTGRES_PASSWORD=pg -p 127.0.0.1:55433:5432 pgvector/pgvector:pg18 -c max_connections=600
//   NODES=8 CHAOS_SECONDS=90 node examples/node-sync/tests/mesh.mjs
import { spawn, execFileSync } from "node:child_process";
import { mkdtempSync, rmSync, openSync, readFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import net from "node:net";

const BIN = process.env.BOSBASE_BIN || "/tmp/bosbase-node-test";
const PG = process.env.PG_CONTAINER || "ns-pg";
const PG_PORT = process.env.PG_PORT || "55433";
const N = Number(process.env.NODES || 8);
const CHAOS = Number(process.env.CHAOS_SECONDS || 90);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const work = mkdtempSync(join(tmpdir(), "node-mesh-"));
const pick = (list) => list[Math.floor(Math.random() * list.length)];

let passed = 0;
let failed = 0;
function check(name, ok, detail) {
    ok ? passed++ : failed++;
    console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok || detail === undefined ? "" : " -> " + JSON.stringify(detail).slice(0, 900)}`);
}

const link = { delay: 0, cut: 0, cuts: 0 };
function proxy(n) {
    const server = net.createServer((client) => {
        client.on("error", () => {});
        if (n.partitioned) return client.destroy();
        const upstream = net.connect(n.port, "127.0.0.1");
        upstream.on("error", () => client.destroy());
        client.on("close", () => upstream.destroy());
        upstream.on("close", () => setTimeout(() => client.end(), link.delay + 5));
        client.on("data", (d) => setTimeout(() => upstream.writable && upstream.write(d), link.delay));
        upstream.on("data", (d) =>
            setTimeout(() => {
                if (!client.writable) return;
                if (n.partitioned || Math.random() < link.cut) {
                    link.cuts++;
                    client.write(d.subarray(0, Math.floor(d.length / 2)));
                    client.destroy();
                    upstream.destroy();
                    return;
                }
                client.write(d);
            }, link.delay),
        );
    });
    server.listen(n.proxyPort, "127.0.0.1");
    return server;
}

const psql = (sql, db = "postgres") => execFileSync("docker", ["exec", PG, "psql", "-U", "postgres", "-d", db, "-tAc", sql], { maxBuffer: 64 << 20 }).toString().trim();
const env = (n) => ({
    ...process.env,
    SASSPB_POSTGRES_URL: `postgres://postgres:pg@127.0.0.1:${PG_PORT}/${n.db}?sslmode=disable`,
    BS_ENCRYPTION_KEY: "0123456789abcdef0123456789abcdef",
    NODE_SYNC_ENABLED: "true",
    NODE_SYNC_ALLOW_HTTP: "true",
    BOSBASE_ALLOW_PRIVATE_UPSTREAMS: "true",
    NODE_SYNC_INTERVAL: "2",
    NODE_SYNC_PUBLIC_URL: `http://127.0.0.1:${n.proxyPort}`,
});
async function start(n) {
    const log = openSync(join(work, n.name + ".log"), "a");
    n.process = spawn(BIN, ["serve", "--dev=false", `--http=127.0.0.1:${n.port}`, "--dir", join(work, n.name)], { env: env(n), stdio: ["ignore", log, log] });
    for (let i = 0; i < 240; i++) {
        try {
            if ((await fetch(n.url + "/api/health")).ok) {
                n.alive = true;
                return;
            }
        } catch {}
        await sleep(250);
    }
    throw new Error(n.name + " did not start, see " + work);
}
async function api(n, method, path, body, token = n.token) {
    const res = await fetch(n.url + path, {
        method,
        headers: { "Content-Type": "application/json", ...(token ? { Authorization: token } : {}) },
        body: body ? JSON.stringify(body) : undefined,
    });
    let data = null;
    try {
        data = await res.json();
    } catch {}
    return { status: res.status, body: data };
}
async function mcp(n, name, args) {
    const r = await api(n, "POST", "/api/mcp", { jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: args } });
    const result = r.body?.result;
    if (!result) return { error: JSON.stringify(r.body) };
    const text = result.content[0].text;
    return result.isError ? { error: text } : JSON.parse(text);
}
async function must(promise, what) {
    const out = await promise;
    if (out?.error || out?.status >= 400) throw new Error(what + ": " + JSON.stringify(out).slice(0, 400));
    return out;
}

const all = []; // every started node, to stop them at the end
async function setup(i) {
    const n = { i, name: "n" + i, port: 8200 + i, proxyPort: 9200 + i, db: "mesh_" + i, subs: [] };
    n.url = `http://127.0.0.1:${n.port}`;
    psql(`DROP DATABASE IF EXISTS ${n.db} WITH (FORCE)`);
    psql(`CREATE DATABASE ${n.db}`);
    execFileSync(BIN, ["superuser", "upsert", "admin@example.com", "password123456", "--dir", join(work, n.name)], { env: env(n), stdio: "pipe" });
    n.proxy = proxy(n);
    all.push(n);
    await start(n);
    n.token = (await api(n, "POST", "/api/collections/_superusers/auth-with-password", { identity: "admin@example.com", password: "password123456" }, "")).body.token;
    n.id = (await must(api(n, "GET", "/api/node"), "identity")).body.nodeId;
    return n;
}

async function pair(a, b) {
    const invite = await must(mcp(a, "node_peer", { action: "invite" }), "invite");
    const join_ = await must(mcp(b, "node_peer", { action: "join", invite: invite.invite, alias: a.name }), "join");
    await must(mcp(a, "node_peer", { action: "approve", peer: b.id, verificationCode: join_.verificationCode }), "approve");
}

const fields = [{ name: "name", type: "text" }, { name: "price", type: "number" }, { name: "note", type: "text" }];
let seq = 0;
async function addRecord(n, collection) {
    const i = ++seq;
    await api(n, "POST", `/api/collections/${collection}/records`, { name: `${n.name}-item${i}`, price: i, note: "v1" });
}
async function recordIds(n, collection) {
    return ((await api(n, "GET", `/api/collections/${collection}/records?perPage=500&fields=id`)).body?.items || []).map((r) => r.id);
}

// one random write on the data a node publishes; deletes are rare, so that the delete guard rarely stops a copy
async function write(n, collection, space) {
    const roll = Math.random();
    if (roll < 0.35) return addRecord(n, collection);
    if (roll < 0.65) {
        const id = pick(await recordIds(n, collection));
        return id && api(n, "PATCH", `/api/collections/${collection}/records/${id}`, { note: "u" + ++seq, price: seq });
    }
    if (roll < 0.70) {
        const id = pick(await recordIds(n, collection));
        return id && api(n, "DELETE", `/api/collections/${collection}/records/${id}`);
    }
    if (roll < 0.90) return mcp(n, "memory_store", { space, title: `${n.name} fact ${++seq}`, content: `fact ${seq} of ${n.name}` });
    const items = (await mcp(n, "memory_list", { space, limit: 100 })).memories || [];
    const m = pick(items);
    return m && mcp(n, "memory_update", { space, id: m.id, content: "revised " + ++seq });
}

const snapshot = (n, table) => psql(`SELECT COALESCE(string_agg(concat_ws('|', id, name, price, note), E'\\n' ORDER BY id), '') FROM ${table}`, n.db);
const memorySnapshot = (n, spaceName) =>
    psql(`SELECT COALESCE(string_agg(concat_ws('|', m.title, md5(m.content)), E'\\n' ORDER BY m.title, m.content), '') FROM _mcp_memories m
        JOIN _mcp_spaces s ON m.owner = 'space:' || s.id WHERE s.name = '${spaceName}'`, n.db);

async function main() {
    console.log(`starting ${N} nodes`);
    const nodes = [];
    for (let i = 1; i <= N; i++) nodes.push(await setup(i));
    const [hub, ...spokes] = nodes;

    // the data of every node: the same names everywhere, to provoke collisions
    for (const n of nodes) {
        const published = n === hub ? "catalog" : "reports";
        for (const c of [published, "private_data"]) await must(api(n, "POST", "/api/collections", { name: c, type: "base", fields }), "collection " + c);
        await must(mcp(n, "space", { action: "create", name: "kb" }), "space");
        for (let i = 0; i < 20; i++) await addRecord(n, published);
        await addRecord(n, "private_data");
        for (let i = 0; i < 5; i++) await mcp(n, "memory_store", { space: "kb", title: `${n.name} start ${i}`, content: "start " + i });
        n.published = published;
        n.privateBefore = snapshot(n, "private_data");
    }

    const ring = spokes.map((n, i) => [n, spokes[(i + 1) % spokes.length]]);
    const links = [...spokes.map((s) => [hub, s]), ...ring];
    for (const [a, b] of links) await pair(a, b);
    check(`${links.length} pairings between ${N} nodes`, true);

    const peersOf = (n) => links.filter((l) => l.includes(n)).map(([a, b]) => (a === n ? b : a));
    for (const n of nodes) {
        await must(mcp(n, "node_share", { action: "publish", name: "share", resources: ["collection:" + n.published, "space:kb"], peers: peersOf(n).map((p) => p.id) }), "publish");
    }
    for (const n of nodes) {
        for (const source of peersOf(n)) {
            const s = await must(mcp(n, "node_share", { action: "subscribe", peer: source.id, publication: "share" }), "subscribe");
            n.subs.push({ id: s.subscription, source });
        }
    }
    const total = nodes.reduce((a, n) => a + n.subs.length, 0);
    check(`${total} subscriptions created, the hub has ${hub.subs.length} sources`, hub.subs.length === N - 1);

    // ---------------- chaos
    console.log(`chaos for ${CHAOS}s: writes everywhere, lossy links, partitions, killed processes`);
    link.delay = 30;
    link.cut = 0.15;
    const end = Date.now() + CHAOS * 1000;
    let writes = 0;
    let kills = 0;
    let partitions = 0;
    const writers = nodes.map(async (n) => {
        while (Date.now() < end) {
            if (n.alive) {
                try {
                    await write(n, n.published, "kb");
                    writes++;
                } catch {} // the node was killed during the request
            }
            await sleep(150 + Math.random() * 250);
        }
    });
    const chaos = (async () => {
        while (Date.now() < end - 6000) {
            const n = pick(nodes);
            if (Math.random() < 0.5) {
                partitions++;
                n.partitioned = true;
                await sleep(5000);
                n.partitioned = false;
            } else {
                kills++;
                n.alive = false;
                n.process.kill("SIGKILL");
                await sleep(2500);
                await start(n);
            }
            await sleep(1000);
        }
    })();
    await Promise.all([...writers, chaos]);
    console.log(`     ${writes} writes, ${kills} kills, ${partitions} partitions, ${link.cuts} connections cut`);

    // ---------------- heal and converge
    link.delay = 0;
    link.cut = 0;
    const healed = Date.now();
    let confirmed = 0;
    let pending = [];
    while (Date.now() - healed < 180000) {
        pending = [];
        for (const n of nodes) {
            const all = (await mcp(n, "node_share", { action: "status" })).subscriptions || [];
            for (const s of all) {
                if (s.state === "paused") {
                    confirmed++;
                    await mcp(n, "node_share", { action: "confirm", subscription: s.subscription });
                }
                const sub = n.subs.find((x) => x.id === s.subscription);
                sub.status = s;
                const head = Number(psql("SELECT head FROM _node_publications", sub.source.db));
                const dirty = Number(psql("SELECT COUNT(*) FROM _node_dirty", sub.source.db));
                if (s.state !== "idle" || s.cursor !== head || dirty > 0) pending.push(`${n.name}<-${sub.source.name}:${s.state} ${s.cursor}/${head} ${s.lastError}`);
            }
        }
        if (!pending.length) break;
        await sleep(2000);
    }
    check(`all ${total} subscriptions caught up after healing (${Math.round((Date.now() - healed) / 1000)}s)`, !pending.length, pending);
    if (confirmed) console.log(`     ${confirmed} paused mass deletes confirmed`);

    // ---------------- every copy equals its source
    const different = [];
    let rows = 0;
    for (const n of nodes) {
        for (const sub of n.subs) {
            const s = sub.status;
            const want = snapshot(sub.source, sub.source.published);
            const got = snapshot(n, s.collections[0]);
            rows += want.split("\n").length;
            if (want !== got) different.push({ node: n.name, source: sub.source.name, collection: [want.split("\n").length, got.split("\n").length] });
            const wantMem = memorySnapshot(sub.source, "kb");
            const gotMem = memorySnapshot(n, s.spaceName);
            rows += wantMem.split("\n").length;
            if (wantMem !== gotMem) different.push({ node: n.name, source: sub.source.name, memory: [wantMem.split("\n").length, gotMem.split("\n").length] });
        }
    }
    check(`every copy equals its source (${rows} rows compared)`, !different.length, different);
    check("local private collections are unchanged on all nodes", nodes.every((n) => snapshot(n, "private_data") === n.privateBefore));

    const names = hub.subs.map((s) => s.status.collections[0]);
    check("the hub keeps every source apart despite identical names", new Set(names).size === N - 1 && new Set(hub.subs.map((s) => s.status.spaceName)).size === N - 1, names);
    const mixed = hub.subs.filter((s) => snapshot(hub, s.status.collections[0]).split("\n").some((line) => line && !line.split("|")[1].startsWith(s.source.name + "-")));
    check("no row ended up under the wrong source", !mixed.length, mixed.map((s) => s.source.name));

    // a spoke only sees what its direct peers offer it, and nothing is forwarded
    const [a, b] = spokes;
    const strangers = spokes.filter((s) => s !== a && !peersOf(a).includes(s));
    const seen = (await mcp(a, "node_peer", { action: "list" })).peers.map((p) => p.id);
    check("a node knows only its own peers", strangers.every((s) => !seen.includes(s.id)) && seen.length === peersOf(a).length, seen);
    const forwarded = await mcp(b, "node_share", { action: "publish", name: "fwd", resources: ["collection:" + b.subs[0].status.collections[0]], peers: [hub.id] });
    check("a received copy can't be passed on", /forwarding_not_allowed/.test(forwarded.error || ""), forwarded);

    // one disconnect leaves the others working
    await mcp(a, "node_peer", { action: "disconnect", peer: hub.id });
    const before = snapshot(a, a.subs.find((s) => s.source === hub).status.collections[0]);
    await addRecord(hub, "catalog");
    const other = b.subs.find((s) => s.source === hub);
    let synced = false;
    for (let i = 0; i < 60 && !synced; i++) {
        await sleep(1000);
        synced = snapshot(b, other.status.collections[0]) === snapshot(hub, "catalog");
    }
    check("after one node disconnects the others keep syncing", synced);
    check("the disconnected node keeps its copy and gets nothing new", snapshot(a, a.subs.find((s) => s.source === hub).status.collections[0]) === before);

    const rss = nodes.map((n) => Math.round(Number(readFileSync(`/proc/${n.process.pid}/status`, "utf8").match(/VmRSS:\s+(\d+)/)[1]) / 1024));
    console.log(`     memory per node (MB): ${rss.join(" ")}`);
    const panics = nodes.filter((n) => /panic:|fatal error:|node sync panic/.test(readFileSync(join(work, n.name + ".log"), "utf8")));
    check("no node panicked", !panics.length, panics.map((n) => n.name));
}

process.on("unhandledRejection", (e) => console.log("unhandled: " + e));
try {
    await main();
} catch (e) {
    failed++;
    console.log("FAIL " + (e.stack || e));
} finally {
    console.log(`\n${passed} passed, ${failed} failed`);
    if (failed) console.log("logs: " + work);
    else rmSync(work, { recursive: true, force: true });
    for (const n of all) n.process?.kill("SIGKILL");
    process.exit(failed ? 1 : 0);
}
