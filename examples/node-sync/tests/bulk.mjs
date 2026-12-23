// Sync of a large data set between two nodes: first sync, incremental changes, a slow lossy link with a killed
// subscriber in the middle of the transfer, and a full resync. Same prerequisites as mesh.mjs.
//
//   RECORDS=100000 MEMORIES=20000 node examples/node-sync/tests/bulk.mjs
import { spawn, execFileSync } from "node:child_process";
import { mkdtempSync, rmSync, openSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import net from "node:net";

const BIN = process.env.BOSBASE_BIN || "/tmp/bosbase-node-test";
const PG = process.env.PG_CONTAINER || "ns-pg";
const PG_PORT = process.env.PG_PORT || "55433";
const RECORDS = Number(process.env.RECORDS || 100000);
const MEMORIES = Number(process.env.MEMORIES || 20000);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const work = mkdtempSync(join(tmpdir(), "node-bulk-"));

let passed = 0;
let failed = 0;
function check(name, ok, detail) {
    ok ? passed++ : failed++;
    console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok || detail === undefined ? "" : " -> " + JSON.stringify(detail).slice(0, 700)}`);
}

const link = { delay: 0, cut: 0, cuts: 0, bytes: 0 };
function proxy(listen, target) {
    const server = net.createServer((client) => {
        client.on("error", () => {});
        const upstream = net.connect(target, "127.0.0.1");
        upstream.on("error", () => client.destroy());
        client.on("close", () => upstream.destroy());
        upstream.on("close", () => setTimeout(() => client.end(), link.delay + 5));
        const forward = (to, d) => (link.delay ? setTimeout(() => to.writable && to.write(d), link.delay) : to.write(d));
        client.on("data", (d) => forward(upstream, d));
        upstream.on("data", (d) => {
            link.bytes += d.length;
            if (link.cut && Math.random() < link.cut) {
                link.cuts++;
                client.destroy();
                upstream.destroy();
                return;
            }
            forward(client, d);
        });
    });
    server.listen(listen, "127.0.0.1");
    return server;
}

const psql = (sql, db = "postgres") => execFileSync("docker", ["exec", PG, "psql", "-U", "postgres", "-d", db, "-v", "ON_ERROR_STOP=1", "-tAc", sql], { maxBuffer: 64 << 20 }).toString().trim();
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
const all = [];
async function start(n) {
    const log = openSync(join(work, n.name + ".log"), "a");
    n.process = spawn(BIN, ["serve", "--dev=false", `--http=127.0.0.1:${n.port}`, "--dir", join(work, n.name)], { env: env(n), stdio: ["ignore", log, log] });
    for (let i = 0; i < 240; i++) {
        try {
            if ((await fetch(n.url + "/api/health")).ok) return;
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
    if (res.status >= 400) throw new Error(`${method} ${path}: ${res.status} ${JSON.stringify(data)}`);
    return data;
}
async function setup(name, i) {
    const n = { name, port: 8300 + i, proxyPort: 9300 + i, db: "bulk_" + name };
    n.url = `http://127.0.0.1:${n.port}`;
    psql(`DROP DATABASE IF EXISTS ${n.db} WITH (FORCE)`);
    psql(`CREATE DATABASE ${n.db}`);
    execFileSync(BIN, ["superuser", "upsert", "admin@example.com", "password123456", "--dir", join(work, name)], { env: env(n), stdio: "pipe" });
    proxy(n.proxyPort, n.port).unref();
    all.push(n);
    await start(n);
    n.token = (await api(n, "POST", "/api/collections/_superusers/auth-with-password", { identity: "admin@example.com", password: "password123456" }, "")).token;
    return n;
}

const uuid7 = (col) => `'00000000-0000-7000-8000-' || lpad(${col}::text, 12, '0')`;
const recordsDigest = (n, table) => psql(`SELECT count(*) || ':' || md5(COALESCE(string_agg(concat_ws('|', id, name, price, body), ',' ORDER BY id), '')) FROM ${table}`, n.db);
const memoryDigest = (n, space) =>
    psql(`SELECT count(*) || ':' || md5(COALESCE(string_agg(concat_ws('|', m.title, m.content), ',' ORDER BY m.title), ''))
        FROM _mcp_memories m JOIN _mcp_spaces s ON m.owner = 'space:' || s.id WHERE s.name = '${space}'`, n.db);

async function main() {
    const A = await setup("a", 1);
    const B = await setup("b", 2);
    await api(A, "POST", "/api/collections", { name: "articles", type: "base", fields: [{ name: "name", type: "text" }, { name: "price", type: "number" }, { name: "body", type: "text" }] });
    await api(A, "POST", "/api/memory/spaces", { name: "kb" }).catch(async () => {
        await api(A, "POST", "/api/mcp", { jsonrpc: "2.0", id: 1, method: "tools/call", params: { name: "space", arguments: { action: "create", name: "kb" } } });
    });
    const spaceId = psql("SELECT id FROM _mcp_spaces WHERE name = 'kb'", A.db);

    console.log(`seeding ${RECORDS} records and ${MEMORIES} memories`);
    psql(`INSERT INTO articles (id, name, price, body) SELECT ${uuid7("i")}, 'article ' || i, i, repeat(md5(i::text), 8) FROM generate_series(1, ${RECORDS}) i`, A.db);
    psql(`INSERT INTO _mcp_memories (owner, "ownerCollection", title, content) SELECT 'space:${spaceId}', '_mcp_spaces', 'note ' || lpad(i::text, 8, '0'), 'knowledge ' || repeat(md5(i::text), 8) FROM generate_series(1, ${MEMORIES}) i`, A.db);

    const invite = await api(A, "POST", "/api/node/invites", {});
    const joined = await api(B, "POST", "/api/node/peers/join", { invite: invite.invite, alias: "hq" });
    const peers = (await api(A, "GET", "/api/node")).peers;
    await api(A, "POST", `/api/node/peers/${peers[0].id}/approve`, { verificationCode: joined.verificationCode });

    let t = Date.now();
    await api(A, "POST", "/api/node/publications", { name: "all", resources: ["collection:articles", "space:kb"], peers: [peers[0].id] });
    console.log(`     publish: ${((Date.now() - t) / 1000).toFixed(1)}s`);

    const sub = await api(B, "POST", "/api/node/subscriptions", { peer: "hq", publication: "all" });
    const status = () => api(B, "GET", "/api/node/subscriptions/" + sub.subscription);
    const copy = () => status().then((s) => s.collections[0]);

    async function converge(label, items, seconds = 3600, hook) {
        const begin = Date.now();
        const bytes = link.bytes;
        let last = 0;
        await api(B, "POST", `/api/node/subscriptions/${sub.subscription}/sync`, {}).catch(() => {});
        while (Date.now() - begin < seconds * 1000) {
            await sleep(500);
            let s;
            try {
                s = await status();
            } catch {
                continue; // the node is restarting
            }
            if (s.state === "paused") await api(B, "POST", `/api/node/subscriptions/${sub.subscription}/confirm`, {}).catch(() => {});
            const head = Number(psql("SELECT head FROM _node_publications", A.db));
            const dirty = Number(psql("SELECT count(*) FROM _node_dirty", A.db));
            if (hook) await hook(s, head);
            if (Date.now() - last > 30000) {
                last = Date.now();
                console.log(`     ${label}: ${s.state} ${s.cursor}/${head}${s.lastError ? " (" + s.lastError.slice(0, 80) + ")" : ""}`);
            }
            if (s.state === "idle" && s.cursor === head && dirty === 0) {
                const elapsed = (Date.now() - begin) / 1000;
                console.log(`     ${label}: ${items} items in ${elapsed.toFixed(1)}s (${Math.round(items / elapsed)}/s), ${((link.bytes - bytes) / 1e6).toFixed(1)} MB on the wire`);
                return true;
            }
        }
        console.log(`     ${label}: gave up after ${seconds}s`);
        return false;
    }
    const equal = async (label) => {
        const s = await status();
        const want = [recordsDigest(A, "articles"), memoryDigest(A, "kb")];
        const got = [recordsDigest(B, await copy()), memoryDigest(B, s.spaceName)];
        check(`${label}: ${want[0].split(":")[0]} records and ${want[1].split(":")[0]} memories are identical`, want.join() === got.join(), { want, got });
    };

    check("first sync finishes", await converge("first sync", RECORDS + MEMORIES));
    await equal("first sync");

    const changes = Math.floor(RECORDS / 10);
    psql(`UPDATE articles SET price = price + 1 WHERE id IN (SELECT id FROM articles ORDER BY id LIMIT ${changes})`, A.db);
    psql(`INSERT INTO articles (id, name, price, body) SELECT ${uuid7("i")}, 'new ' || i, i, 'fresh' FROM generate_series(${RECORDS + 1}, ${RECORDS + changes}) i`, A.db);
    psql(`DELETE FROM articles WHERE id IN (SELECT id FROM articles ORDER BY id DESC OFFSET ${changes} LIMIT 500)`, A.db);
    psql(`UPDATE _mcp_memories SET content = content || ' (revised)' WHERE title < 'note ${String(Math.floor(MEMORIES / 10)).padStart(8, "0")}'`, A.db);
    check("incremental sync finishes", await converge("incremental", changes * 2 + 500 + MEMORIES / 10));
    await equal("incremental");

    // a slow link that drops connections, and the subscriber is killed in the middle
    link.delay = 100;
    link.cut = 0.25;
    psql(`UPDATE articles SET body = body || ' second pass' WHERE id IN (SELECT id FROM articles ORDER BY id LIMIT ${changes})`, A.db);
    let killed = null;
    const start_ = () => Number(psql("SELECT cursor FROM _node_subscriptions", B.db));
    const from = start_();
    const ok = await converge("bad link", changes, 3600, async (s, head) => {
        if (!killed && s.cursor > from && s.cursor < head) {
            killed = s.cursor;
            B.process.kill("SIGKILL");
            await sleep(1000);
            await start(B);
        }
    });
    check(`the transfer continues after the node was killed (at position ${killed})`, ok && killed !== null, { killed });
    console.log(`     connections cut: ${link.cuts}`);
    link.delay = 0;
    link.cut = 0;
    await equal("bad link");

    // the publisher database loses its positions, as after a restore from a backup
    psql("DELETE FROM _node_checkpoints", A.db);
    psql(`UPDATE articles SET price = price + 1 WHERE id = (SELECT id FROM articles ORDER BY id LIMIT 1)`, A.db);
    let resynced = false;
    const full = await converge("full resync", RECORDS + MEMORIES, 3600, async (s) => {
        resynced = resynced || s.resyncing;
    });
    check("a full resync runs and finishes", full && resynced, { full, resynced });
    await equal("full resync");
}

try {
    await main();
} catch (e) {
    failed++;
    console.log("FAIL " + (e.stack || e));
} finally {
    for (const n of all) n.process?.kill("SIGKILL");
    console.log(`\n${passed} passed, ${failed} failed`);
    if (failed) console.log("logs: " + work);
    else rmSync(work, { recursive: true, force: true });
    process.exit(failed ? 1 : 0);
}
