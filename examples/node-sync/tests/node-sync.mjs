// End to end test of node sharing (docs/node-sync-protocol.md) over a bad network.
//
// It needs PostgreSQL with pgvector and a built server:
//   go build -o /tmp/bosbase-node-test ./examples/base
//   docker run -d --name ns-pg -e POSTGRES_PASSWORD=pg -p 127.0.0.1:55433:5432 pgvector/pgvector:pg18
//   BOSBASE_BIN=/tmp/bosbase-node-test PG_CONTAINER=ns-pg node examples/node-sync/tests/node-sync.mjs
//
// Three nodes are started. All the traffic between them goes through local proxies that add latency, cut
// connections in the middle of an answer and can partition a node.
import { spawn, execFileSync } from "node:child_process";
import { mkdtempSync, rmSync, openSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import http from "node:http";
import net from "node:net";

const BIN = process.env.BOSBASE_BIN || "/tmp/bosbase-node-test";
const PG = process.env.PG_CONTAINER || "ns-pg";
const PG_PORT = process.env.PG_PORT || "55433";
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const work = mkdtempSync(join(tmpdir(), "node-sync-"));

let passed = 0;
let failed = 0;
function check(name, ok, detail) {
    if (ok) passed++;
    else failed++;
    console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok || detail === undefined ? "" : " -> " + JSON.stringify(detail).slice(0, 600)}`);
}

// ---------------------------------------------------------------- bad network
const net_ = { delay: 0, cut: 0, down: false, cuts: 0, captured: null };
function proxy(listen, target) {
    const server = net.createServer((client) => {
        client.on("error", () => {});
        if (net_.down) return client.destroy();
        const upstream = net.connect(target, "127.0.0.1");
        upstream.on("error", () => client.destroy());
        client.on("close", () => upstream.destroy());
        upstream.on("close", () => client.end());
        client.on("data", (d) => {
            const text = d.toString("latin1");
            if (!net_.captured && text.startsWith("GET /api/sync/v1/publications/")) net_.captured = { port: listen, raw: text };
            setTimeout(() => upstream.writable && upstream.write(d), net_.delay);
        });
        upstream.on("data", (d) => {
            setTimeout(() => {
                if (!client.writable) return;
                if (net_.down || Math.random() < net_.cut) {
                    net_.cuts++;
                    client.write(d.subarray(0, Math.floor(d.length / 2)));
                    client.destroy();
                    upstream.destroy();
                    return;
                }
                client.write(d);
            }, net_.delay);
        });
    });
    server.listen(listen, "127.0.0.1");
    return server;
}

// ---------------------------------------------------------------- nodes
const nodes = {};
function psql(sql, db = "postgres") {
    return execFileSync("docker", ["exec", PG, "psql", "-U", "postgres", "-d", db, "-tAc", sql]).toString().trim();
}
function nodeEnv(n) {
    return {
        ...process.env,
        SASSPB_POSTGRES_URL: `postgres://postgres:pg@127.0.0.1:${PG_PORT}/${n.db}?sslmode=disable`,
        BS_ENCRYPTION_KEY: "0123456789abcdef0123456789abcdef",
        NODE_SYNC_ENABLED: "true",
        NODE_SYNC_ALLOW_HTTP: "true",
        BOSBASE_ALLOW_PRIVATE_UPSTREAMS: "true",
        NODE_SYNC_INTERVAL: "1",
        NODE_SYNC_PUBLIC_URL: `http://127.0.0.1:${n.proxyPort}`,
    };
}
async function start(n) {
    const log = openSync(join(work, n.name + ".log"), "a");
    n.process = spawn(BIN, ["serve", "--dev=false", `--http=127.0.0.1:${n.port}`, "--dir", join(work, n.name)], { env: nodeEnv(n), stdio: ["ignore", log, log] });
    for (let i = 0; i < 120; i++) {
        try {
            if ((await fetch(n.url + "/api/health")).ok) return;
        } catch {}
        await sleep(500);
    }
    throw new Error("node " + n.name + " did not start, see " + work);
}
async function setup(name, i) {
    const n = { name, port: 8110 + i, proxyPort: 9110 + i, db: "node_" + name };
    n.url = `http://127.0.0.1:${n.port}`;
    psql(`DROP DATABASE IF EXISTS ${n.db} WITH (FORCE)`);
    psql(`CREATE DATABASE ${n.db}`);
    execFileSync(BIN, ["superuser", "upsert", "admin@example.com", "password123456", "--dir", join(work, name)], { env: nodeEnv(n), stdio: "pipe" });
    n.proxy = proxy(n.proxyPort, n.port);
    await start(n);
    const auth = await api(n, "POST", "/api/collections/_superusers/auth-with-password", { identity: "admin@example.com", password: "password123456" }, "");
    n.token = auth.body.token;
    nodes[name] = n;
    return n;
}
async function api(n, method, path, body, token = n.token, headers = {}) {
    const res = await fetch(n.url + path, {
        method,
        headers: { "Content-Type": "application/json", ...(token ? { Authorization: token } : {}), ...headers },
        body: body ? JSON.stringify(body) : undefined,
    });
    const text = await res.text();
    let parsed = text;
    try {
        parsed = JSON.parse(text);
    } catch {}
    return { status: res.status, body: parsed };
}
async function mcp(n, name, args) {
    const r = await api(n, "POST", "/api/mcp", { jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: args } });
    const result = r.body.result;
    if (!result) return { error: JSON.stringify(r.body) };
    const text = result.content[0].text;
    return result.isError ? { error: text } : JSON.parse(text);
}
// retries the calls that need the peer while the network is bad
async function retry(fn) {
    let out;
    for (let i = 0; i < 30; i++) {
        out = await fn();
        if (!out?.error || !/unreachable/.test(out.error)) return out;
        await sleep(500);
    }
    return out;
}
async function until(fn, seconds = 90) {
    let last;
    for (let i = 0; i < seconds * 4; i++) {
        last = await fn();
        if (last) return last;
        await sleep(250);
    }
    return null;
}
const subStatus = (n, id) => mcp(n, "node_share", { action: "status", subscription: id });
async function synced(n, id, publisher) {
    // up to date with everything the publisher has now
    await mcp(n, "node_share", { action: "sync", subscription: id });
    await sleep(300);
    return until(async () => {
        const s = await subStatus(n, id);
        if (s.state === "idle" && s.lag === 0 && s.failures === 0) return s;
        if (s.state === "unreachable") await mcp(n, "node_share", { action: "sync", subscription: id });
        return null;
    });
}
async function memories(n, space) {
    const r = await mcp(n, "memory_list", { space, limit: 200 });
    return r.memories || r.items || [];
}
async function records(n, collection) {
    const r = await api(n, "GET", `/api/collections/${collection}/records?perPage=500&sort=name`);
    return r.body.items || [];
}
async function createCollection(n, name, fields, type = "base") {
    const r = await api(n, "POST", "/api/collections", { name, type, fields });
    if (r.status !== 200) throw new Error("create collection " + name + ": " + JSON.stringify(r.body));
    return r.body;
}

async function main() {
    const A = await setup("a", 1);
    const B = await setup("b", 2);
    const C = await setup("c", 3);

    // ---------------- data: B has a collection, records and memories with the same names as A
    const fields = [{ name: "name", type: "text" }, { name: "price", type: "number" }, { name: "note", type: "text" }, { name: "cost", type: "number" },
        { name: "tags", type: "select", maxSelect: 3, values: ["x", "y", "z"] }, { name: "info", type: "json" }, { name: "active", type: "bool" }, { name: "since", type: "date" }];
    for (const n of [A, B]) await createCollection(n, "products", fields);
    await createCollection(B, "orders", [{ name: "name", type: "text" }]);
    const pid = (i) => "00000000-0000-7000-8000-" + String(i).padStart(12, "0");
    const rec = (i, extra = {}) => ({ id: pid(i), name: "item" + String(i).padStart(3, "0"), price: i, note: "n" + i, cost: i * 7,
        tags: ["x"], info: { a: i }, active: true, since: "2026-01-02 03:04:05.000Z", ...extra });
    for (let i = 1; i <= 30; i++) await api(A, "POST", "/api/collections/products/records", rec(i));
    await api(B, "POST", "/api/collections/products/records", rec(1, { name: "B-OWN", price: 999 }));
    const localBefore = JSON.stringify(await records(B, "products"));
    await mcp(A, "space", { action: "create", name: "kb" });
    await mcp(B, "space", { action: "create", name: "kb" });
    await mcp(A, "memory_store", { space: "kb", title: "Refunds", path: "policy/refunds", content: "Refunds are accepted within 30 days." });
    await mcp(B, "memory_store", { space: "kb", title: "Refunds", path: "policy/refunds", content: "B's own refund note." });
    await mcp(A, "memory_store", { title: "Secret of A", content: "private superuser memory, never published" });

    // ---------------- pairing with negotiated directions
    const invite = await mcp(A, "node_peer", { action: "invite" });
    check("invite created", invite.invite?.startsWith("bbnode1."), invite);
    const join = await retry(() => mcp(B, "node_peer", { action: "join", invite: invite.invite, alias: "hq" }));
    check("B joins (both directions)", join.direction === "both" && /^\d{3}-\d{3}$/.test(join.verificationCode), join);
    const reuse = await mcp(C, "node_peer", { action: "join", invite: invite.invite, alias: "hq" });
    check("a used invite is rejected", /invite_expired/.test(reuse.error || ""), reuse);
    let list = await mcp(A, "node_peer", { action: "list" });
    const bOnA = list.peers[0];
    check("the inviting side does not show the verification code", !JSON.stringify(list).includes(join.verificationCode) && bOnA.verificationCode === undefined, list);
    const onB = await mcp(B, "node_peer", { action: "list" });
    check("the joining side still shows it", onB.peers[0].verificationCode === join.verificationCode, onB);
    const early = await mcp(A, "node_share", { action: "publish", name: "kb", resources: ["space:kb"], peers: [bOnA.id] });
    check("nothing can be published before approval", /not_approved/.test(early.error || ""), early);
    const wrong = await mcp(A, "node_peer", { action: "approve", peer: bOnA.id, verificationCode: "000-000" });
    check("a wrong verification code is rejected", /code_mismatch/.test(wrong.error || ""), wrong);
    const ok = await mcp(A, "node_peer", { action: "approve", peer: bOnA.id, verificationCode: join.verificationCode });
    check("A approves", ok.status === "active" && ok.direction === "both", ok);

    const inviteC = await api(A, "POST", "/api/node/invites", { direction: "send" });
    const joinC = await retry(async () => (await api(C, "POST", "/api/node/peers/join", { invite: inviteC.body.invite, alias: "hq" })).body);
    check("C joins over HTTP, one way (receive only)", joinC.direction === "receive", joinC);
    list = (await api(A, "GET", "/api/node")).body;
    const cOnA = list.peers.find((p) => p.id !== bOnA.id);
    const okC = await api(A, "POST", `/api/node/peers/${cOnA.id}/approve`, { verificationCode: joinC.verificationCode });
    check("A approves C over HTTP", okC.body.direction === "send", okC.body);

    // ---------------- publish selected resources
    const bad = [["collection:_superusers", "system"], ["collection:users", "auth"]];
    for (const [resource, label] of bad) {
        const r = await mcp(A, "node_share", { action: "publish", name: "bad", resources: [resource], peers: [bOnA.id] });
        check(`${label} collections can't be published`, /not_publishable|resource_not_found/.test(r.error || ""), r);
    }
    const pub = await mcp(A, "node_share", { action: "publish", name: "catalog", resources: ["collection:products", "space:kb"], peers: [bOnA.id, cOnA.id], excludeFields: { products: ["cost"] } });
    check("A publishes a collection and a space", pub.state === "published", pub);

    const offers = await retry(() => mcp(B, "node_share", { action: "offers", peer: "hq" }));
    check("B sees the offered resources", offers.offers?.[0]?.resources?.map((r) => r.name).sort().join() === "collection:products,space:kb", offers);
    const sub = await retry(() => mcp(B, "node_share", { action: "subscribe", peer: "hq", publication: "catalog" }));
    check("B subscribes", !!sub.subscription, sub);
    let status = await synced(B, sub.subscription);
    check("first sync completes", !!status && status.items === 31, status || (await subStatus(B, sub.subscription)));
    const copy = status.collections[0];
    check("the copy is a new collection", copy === "peer_hq_products", status.collections);
    let copied = await records(B, copy);
    check("records copied with their types", copied.length === 30 && copied[0].price === 1 && copied[0].info.a === 1 && copied[0].tags[0] === "x" && copied[0].active === true, copied[0]);
    check("an excluded field does not travel", copied[0].cost === undefined, copied[0]);
    check("local collection with the same name is untouched", JSON.stringify(await records(B, "products")) === localBefore);
    const spaceName = status.spaceName;
    check("memory copy lives in its own space", spaceName === "peer:hq/catalog", spaceName);
    let mems = await memories(B, spaceName);
    check("memory carries its source", mems.length === 1 && mems[0].source?.alias === "hq", mems);
    const own = await memories(B, "kb");
    check("local memory with the same title and path is untouched", own.length === 1 && own[0].content?.includes("B's own") !== false && !own[0].source, own);
    const search = await mcp(B, "memory_search", { query: "secret private superuser" });
    check("unpublished memory is not copied", !JSON.stringify(search).includes("never published"), search);

    // read-only
    const upd = await api(B, "PATCH", `/api/collections/${copy}/records/${copied[0].id}`, { name: "hacked" });
    check("copy records are read-only", upd.status === 403 && /read-only copy/.test(upd.body.message), upd);
    const rm = await api(B, "DELETE", `/api/collections/${copy}/records/${copied[0].id}`);
    check("deleting a copied record says it is read-only", rm.status === 403 && /read-only copy/.test(rm.body.message), rm);
    const add = await api(B, "POST", `/api/collections/${copy}/records`, { name: "extra" });
    check("adding to a copy says it is read-only", add.status === 403 && /read-only copy/.test(add.body.message), add);
    const viaMcp = await mcp(B, "record_update", { collection: copy, id: copied[0].id, data: { name: "hacked" } });
    check("record_update on a copy says it is read-only", /read-only copy/.test(viaMcp.error || ""), viaMcp);
    const memUpd = await mcp(B, "memory_update", { id: mems[0].id, content: "hacked" });
    check("copy memory is read-only", /read-only copy/.test(memUpd.error || ""), memUpd);
    const viaHttp = `/api/memory/spaces/${encodeURIComponent(spaceName)}/memories`;
    const httpUpd = await api(B, "PATCH", `${viaHttp}/${mems[0].id}`, { content: "hacked" });
    check("the space HTTP API says a memory copy is read-only", httpUpd.status === 403 && /read-only copy/.test(httpUpd.body.message), httpUpd);
    const httpDel = await api(B, "DELETE", `${viaHttp}/${mems[0].id}`);
    check("deleting it over HTTP says the same", httpDel.status === 403 && /read-only copy/.test(httpDel.body.message), httpDel);
    const forward = await mcp(B, "node_share", { action: "publish", name: "fwd", resources: ["collection:" + copy], peers: ["hq"] });
    check("a copy can't be forwarded", /forwarding_not_allowed/.test(forward.error || ""), forward);

    // ---------------- one way peer C selects only the collection
    const subC = await retry(async () => (await api(C, "POST", "/api/node/subscriptions", { peer: "hq", publication: "catalog", resources: ["collection:products"] })).body);
    const statusC = await synced(C, subC.subscription);
    check("C receives only the selected collection", !!statusC && statusC.items === 30 && statusC.spaceName === "", statusC || (await subStatus(C, subC.subscription)));
    const reverse = await mcp(C, "node_share", { action: "publish", name: "back", resources: ["public"], peers: ["hq"] });
    check("a receive-only peer can't send", /direction_not_allowed/.test(reverse.error || ""), reverse);
    const reverse2 = await mcp(A, "node_share", { action: "offers", peer: cOnA.id });
    check("the publisher side of a one-way pairing can't receive", /direction_not_allowed|revoked/.test(reverse2.error || ""), reverse2);

    // ---------------- two-way: B shares back
    await mcp(B, "node_share", { action: "publish", name: "from-b", resources: ["collection:orders"], peers: ["hq"] });
    await api(B, "POST", "/api/collections/orders/records", { name: "order-1" });
    const subA = await retry(() => mcp(A, "node_share", { action: "subscribe", peer: bOnA.id, publication: "from-b" }));
    const statusA = await synced(A, subA.subscription);
    check("two-way: A receives B's collection", !!statusA && (await records(A, statusA.collections[0]))[0]?.name === "order-1", statusA || subA);

    // ---------------- changes over a bad network, with a large item and a restart
    net_.delay = 40;
    net_.cut = 0.3;
    const big = "large knowledge ".repeat(40000); // 640 KB, larger than a batch: fetched in pieces
    await api(A, "PATCH", "/api/collections/products/records/" + pid(4), { info: { big } });
    for (let i = 0; i < 12; i++) await mcp(A, "memory_store", { space: "kb", title: "Bulk " + i, content: "bulk note " + i + " " + "y".repeat(40000) });
    status = await synced(B, sub.subscription);
    copied = await records(B, copy);
    check("a large record arrives complete over a lossy link", !!status && copied.find((r) => r.name === "item004")?.info?.big === big, status || (await subStatus(B, sub.subscription)));
    check("the proxy really cut connections", net_.cuts > 0, net_.cuts);
    console.log(`     connections cut by the proxy: ${net_.cuts}`);

    await api(A, "PATCH", "/api/collections/products/records/" + pid(2), { price: 222 });
    await api(A, "DELETE", "/api/collections/products/records/" + pid(3));
    await api(A, "POST", "/api/collections/products/records", rec(31));
    net_.down = true;
    await sleep(2500);
    const during = await records(B, copy);
    check("copy stays readable during a partition", during.length === 30, during.length);
    B.process.kill("SIGKILL");
    await sleep(500);
    net_.down = false;
    await start(B);
    status = await synced(B, sub.subscription);
    copied = await records(B, copy);
    mems = await memories(B, spaceName);
    check("converges after cuts, partition and a killed node", !!status && copied.length === 30 && copied.find((r) => r.name === "item002").price === 222 &&
        !copied.find((r) => r.name === "item003") && !!copied.find((r) => r.name === "item031") && mems.length === 13, status || (await subStatus(B, sub.subscription)));
    net_.delay = 0;
    net_.cut = 0;

    // ---------------- delete guard
    for (let i = 10; i <= 25; i++) await api(A, "DELETE", "/api/collections/products/records/" + pid(i));
    await mcp(B, "node_share", { action: "sync", subscription: sub.subscription });
    const paused = await until(async () => {
        const s = await subStatus(B, sub.subscription);
        return s.state === "paused" ? s : null;
    });
    check("a mass delete pauses the sync", !!paused && /delete_guard/.test(paused.lastError) && (await records(B, copy)).length === 30, paused);
    await mcp(B, "node_share", { action: "confirm", subscription: sub.subscription });
    await until(async () => (await records(B, copy)).length === 14);
    check("confirm applies the deletions", (await records(B, copy)).length === 14, (await records(B, copy)).length);

    // ---------------- editable copy with three-way merge
    const ed = await mcp(B, "node_share", { action: "set_editable", subscription: sub.subscription, editable: true });
    check("copy made editable", ed.editable === true, ed);
    const one = pid(1);
    const two = pid(2);
    await api(B, "PATCH", `/api/collections/${copy}/records/${one}`, { price: 500 });
    await api(B, "PATCH", `/api/collections/${copy}/records/${two}`, { note: "my note" });
    await api(B, "POST", `/api/collections/${copy}/records`, { id: pid(900001), name: "zz-local" });
    await api(A, "PATCH", `/api/collections/products/records/${one}`, { price: 111, note: "from source" });
    await api(A, "DELETE", `/api/collections/products/records/${two}`);
    status = await synced(B, sub.subscription);
    copied = await records(B, copy);
    const first = copied.find((r) => r.id === one);
    check("merge: the source's field is taken, mine is kept", first.price === 500 && first.note === "from source", first);
    check("an edited item survives a source delete", copied.find((r) => r.id === two)?.note === "my note");
    check("local additions are left alone", !!copied.find((r) => r.id === pid(900001)));
    const conflicts = await mcp(B, "node_share", { action: "conflicts", subscription: sub.subscription });
    const c = conflicts.conflicts?.[0];
    check("automatic fields are not conflicts", conflicts.conflicts?.every((x) => !["created", "updated", "createdBy", "updatedBy"].some((f) => f in x.fields)), conflicts);
    check("conflict shows original, mine and theirs", c?.fields?.price?.original === 1 && c.fields.price.mine === 500 && c.fields.price.theirs === 111, conflicts);
    const locked = await mcp(B, "node_share", { action: "set_editable", subscription: sub.subscription, editable: false });
    check("read-only can't be restored over local changes", /local_changes/.test(locked.error || ""), locked);
    await mcp(B, "node_share", { action: "resolve", subscription: sub.subscription, item: c.item, choice: "theirs" });
    check("resolve theirs", (await records(B, copy)).find((r) => r.id === one).price === 111);
    // an item edited locally and then reverted only differs by its automatic fields: read-only must be possible again
    for (const left of (await mcp(B, "node_share", { action: "conflicts", subscription: sub.subscription })).conflicts) {
        await mcp(B, "node_share", { action: "resolve", subscription: sub.subscription, item: left.item, choice: "theirs" });
    }
    const note = (await records(B, copy)).find((r) => r.id === pid(5)).note;
    await api(B, "PATCH", `/api/collections/${copy}/records/${pid(5)}`, { note: "temporary" });
    await api(B, "PATCH", `/api/collections/${copy}/records/${pid(5)}`, { note });
    const ro = await mcp(B, "node_share", { action: "set_editable", subscription: sub.subscription, editable: false });
    check("read-only can be restored after a reverted edit", ro.editable === false, ro);
    await mcp(B, "node_share", { action: "set_editable", subscription: sub.subscription, editable: true });

    // ---------------- forged and replayed requests
    const unsigned = await api(A, "GET", "/api/sync/v1/offers", null, "", { "X-Node-Id": bOnA.id });
    check("an unsigned request is rejected", unsigned.status === 401, unsigned);
    if (net_.captured) {
        const replay = await new Promise((resolve) => {
            const s = net.connect(net_.captured.port - 1000, "127.0.0.1", () => s.write(net_.captured.raw));
            s.once("data", (d) => (resolve(d.toString()), s.destroy()));
        });
        check("a replayed request is rejected", /^HTTP\/1\.1 401/.test(replay), replay.slice(0, 200));
    }
    const guest = await api(A, "GET", "/api/node", null, "");
    check("management needs a superuser", guest.status === 401 || guest.status === 403, guest);

    // ---------------- disconnect: one side is enough, the copy stays
    await mcp(B, "node_share", { action: "set_editable", subscription: sub.subscription, editable: true });
    const bye = await mcp(A, "node_peer", { action: "disconnect", peer: bOnA.id });
    check("A disconnects alone", bye.status === "disconnected", bye);
    await api(A, "POST", "/api/collections/products/records", rec(40));
    await mcp(B, "node_share", { action: "sync", subscription: sub.subscription });
    await sleep(2500);
    status = await subStatus(B, sub.subscription);
    copied = await records(B, copy);
    check("sync stops and the data stays", status.state === "revoked" && copied.length >= 14 && !copied.find((r) => r.name === "item040"), status);
    const purged = await mcp(B, "node_share", { action: "unsubscribe", subscription: sub.subscription, purge: true });
    check("purge removes only synced rows", purged.state === "purged" && purged.localItemsKept === 2 && (await records(B, copy)).map((r) => r.id).sort().join() === [two, pid(900001)].sort().join(), [purged, await records(B, copy)]);
    check("local data is still untouched", JSON.stringify(await records(B, "products")) === localBefore && (await memories(B, "kb")).length === 1);
}

try {
    await main();
} catch (e) {
    failed++;
    console.log("FAIL " + (e.stack || e));
} finally {
    for (const n of Object.values(nodes)) {
        n.process?.kill("SIGKILL");
        n.proxy?.close();
    }
    console.log(`\n${passed} passed, ${failed} failed`);
    if (!failed) rmSync(work, { recursive: true, force: true });
    else console.log("logs: " + work);
    process.exit(failed ? 1 : 0);
}
