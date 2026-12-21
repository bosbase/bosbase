#!/usr/bin/env python3
"""End to end smoke test of a running BosBase server: the database layer (records, filters, transactions, indexes), the
PostgreSQL / pgvector features, auth, files, realtime, the built-in S3, the MCP endpoint and the instant messaging.

    BASE=http://127.0.0.1:8099 SU_EMAIL=admin@example.com SU_PASSWORD=... python3 scripts/smoke-test.py

Use it after a PostgreSQL or pgvector upgrade: it reports the PostgreSQL and pgvector versions the server runs on and
exits with 1 when a check fails. It creates collections named smoke_* (and removes them at the end) and the users
smoke1/smoke2@example.com."""
import http.client, json, os, sys, threading, time, urllib.parse, uuid

BASE = os.environ.get("BASE", "http://127.0.0.1:8099").rstrip("/")
SU_EMAIL, SU_PASSWORD = os.environ.get("SU_EMAIL", "admin@example.com"), os.environ.get("SU_PASSWORD", "Admin12345!")
U = urllib.parse.urlparse(BASE)
ok = bad = 0

def check(cond, what, extra=""):
    global ok, bad
    ok, bad = ok + bool(cond), bad + (not cond)
    print(("PASS  " if cond else "FAIL  ") + what + (f"  {extra}" if extra else ""))

def req(method, path, body=None, token=None, raw=None, headers=None):
    c = http.client.HTTPConnection(U.hostname, U.port, timeout=60)
    h = dict(headers or {})
    if token: h["Authorization"] = token
    data = raw
    if body is not None:
        data = json.dumps(body); h["Content-Type"] = "application/json"
    c.request(method, path, data, h)
    r = c.getresponse(); txt = r.read().decode("utf-8", "replace"); c.close()
    try: return r.status, json.loads(txt) if txt else {}
    except ValueError: return r.status, txt

def multipart(fields, files):
    b = uuid.uuid4().hex; out = b""
    for k, v in fields.items(): out += f'--{b}\r\nContent-Disposition: form-data; name="{k}"\r\n\r\n{v}\r\n'.encode()
    for k, (name, content, ctype) in files.items():
        out += f'--{b}\r\nContent-Disposition: form-data; name="{k}"; filename="{name}"\r\nContent-Type: {ctype}\r\n\r\n'.encode() + content + b"\r\n"
    return out + f"--{b}--\r\n".encode(), {"Content-Type": f"multipart/form-data; boundary={b}"}

def login(coll, ident, pw):
    s, r = req("POST", f"/api/collections/{coll}/auth-with-password", {"identity": ident, "password": pw})
    return r.get("token") if s == 200 else None

def mcp(token, name, args=None):
    s, r = req("POST", "/api/mcp", {"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": name, "arguments": args or {}}}, token)
    try: return json.loads(r["result"]["content"][0]["text"]), r["result"].get("isError", False)
    except Exception: return r, True

# ---- server ------------------------------------------------------------------------------------------------------
s, r = req("GET", "/api/health"); check(s == 200, "health endpoint")
su = login("_superusers", SU_EMAIL, SU_PASSWORD); check(su, "superuser signs in")
if not su: sys.exit(2)
h, _ = mcp(su, "diagnostics_health")
db = (h or {}).get("database", {}) if isinstance(h, dict) else {}
print(f"INFO  database: {db.get('serverVersion', '?')} | pgvector {db.get('pgvector', '?')}")
check(db.get("ok") is True and db.get("serverVersion"), "diagnostics: database reachable, version and pgvector reported", str({k: db.get(k) for k in ('serverVersion', 'pgvector')}))

# ---- collections and records -------------------------------------------------------------------------------------
for n in ("smoke_comments", "smoke_posts", "smoke_vec", "smoke_members"):
    req("DELETE", f"/api/collections/{n}", token=su)
s, posts = req("POST", "/api/collections", {"name": "smoke_posts", "type": "base", "listRule": "", "viewRule": "", "createRule": "", "updateRule": "", "deleteRule": "",
    "fields": [{"name": "title", "type": "text", "required": True}, {"name": "views", "type": "number"}, {"name": "tags", "type": "json"},
               {"name": "status", "type": "select", "values": ["draft", "published"], "maxSelect": 1}, {"name": "doc", "type": "file", "maxSelect": 1, "maxSize": 5242880}],
    "indexes": ["CREATE INDEX idx_smoke_posts_views ON smoke_posts (views)"]}, su)
check(s == 200, "create a base collection with text, number, json, select, file fields and an index", "" if s == 200 else str(posts)[:200])
s, cm = req("POST", "/api/collections", {"name": "smoke_comments", "type": "base", "listRule": "", "viewRule": "", "createRule": "",
    "fields": [{"name": "post", "type": "relation", "collectionId": posts.get("id"), "maxSelect": 1}, {"name": "text", "type": "text"}]}, su)
check(s == 200, "create a collection with a relation")
ids = []
for i in range(25):
    s, rec = req("POST", "/api/collections/smoke_posts/records", {"title": f"post {i}", "views": i * 10, "tags": {"n": i, "even": i % 2 == 0, "kind": "even" if i % 2 == 0 else "odd"}, "status": "published" if i % 2 else "draft"}, su)
    ids.append(rec.get("id"))
check(all(ids), "create 25 records")
s, lst = req("GET", "/api/collections/smoke_posts/records?filter=" + urllib.parse.quote('views >= 100 && status = "published"') + "&sort=-views&perPage=5", token=su)
check(s == 200 and lst["totalItems"] == 7 and lst["items"][0]["views"] == 230, "filter + sort + pagination", f"totalItems={lst.get('totalItems')}")
for expr, want in (('tags.even = true', 13), ('tags.even = false', 12), ('tags.n = 4', 1), ('tags.kind = "even"', 13), ('tags.even != true', 12)):
    s, lst = req("GET", "/api/collections/smoke_posts/records?filter=" + urllib.parse.quote(expr) + "&perPage=1", token=su)
    check(s == 200 and lst.get("totalItems") == want, f"filter on a json field: {expr}", f"{s} {str(lst)[:120]}")
s, c = req("POST", "/api/collections/smoke_comments/records", {"post": ids[3], "text": "hello"}, su)
s, got = req("GET", f"/api/collections/smoke_comments/records/{c['id']}?expand=post", token=su)
check(s == 200 and got.get("expand", {}).get("post", {}).get("title") == "post 3", "relation expand")
s, up = req("PATCH", f"/api/collections/smoke_posts/records/{ids[0]}", {"views": 999}, su); check(s == 200 and up["views"] == 999, "update a record")
s, _ = req("DELETE", f"/api/collections/smoke_posts/records/{ids[1]}", token=su); check(s == 204, "delete a record")
s, bt = req("POST", "/api/batch", {"requests": [{"method": "POST", "url": "/api/collections/smoke_posts/records", "body": {"title": "batch 1"}}, {"method": "POST", "url": "/api/collections/smoke_posts/records", "body": {"title": "batch 2"}}]}, su)
check(s in (200, 403), "batch endpoint answers (a transaction, 403 when batch is disabled in the settings)", f"status {s}")
# concurrent writes
errs = []
def w(i):
    s, _ = req("POST", "/api/collections/smoke_posts/records", {"title": f"c{i}", "views": i}, su)
    if s != 200: errs.append(s)
th = [threading.Thread(target=w, args=(i,)) for i in range(100)]
[t.start() for t in th]; [t.join() for t in th]
check(not errs, "100 concurrent record creates", str(errs[:3]))
body, hdr = multipart({"title": "with file"}, {"doc": ("note.txt", "file content ✓".encode(), "text/plain")})
s, fr = req("POST", "/api/collections/smoke_posts/records", raw=body, headers=hdr, token=su)
check(s == 200 and fr.get("doc"), "upload a file into a record", str(fr)[:100] if s != 200 else "")
if s == 200:
    s, content = req("GET", f"/api/files/smoke_posts/{fr['id']}/{fr['doc']}", token=su)
    check(s == 200 and "file content" in str(content), "download the file")

# ---- auth ---------------------------------------------------------------------------------------------------------
for n in ("smoke1", "smoke2"):
    req("POST", "/api/admin/users", {"name": n, "email": f"{n}@example.com", "password": "Passw0rd!234"}, su)
u1 = login("users", "smoke1@example.com", "Passw0rd!234"); u2 = login("users", "smoke2@example.com", "Passw0rd!234")
check(u1 and u2, "users sign in with a password")
s, rf = req("POST", "/api/collections/users/auth-refresh", token=u1); check(s == 200 and rf.get("token"), "token refresh")
s, _ = req("POST", "/api/collections/smoke_posts/records", {"title": "x"}, "bad.token"); check(s in (200, 400, 401, 403), "an invalid token does not crash the server", f"status {s}")

# ---- realtime -----------------------------------------------------------------------------------------------------
events = []
def sse():
    c = http.client.HTTPConnection(U.hostname, U.port, timeout=15); c.request("GET", "/api/realtime"); r = c.getresponse()
    cid = None; ev = None
    try:
        while True:
            line = r.fp.readline().decode()
            if not line: break
            line = line.strip()
            if line.startswith("event:"): ev = line[6:].strip()
            elif line.startswith("data:"):
                d = json.loads(line[5:])
                if ev == "PB_CONNECT":
                    cid = d["clientId"]; sse.cid = cid; sse.ready.set()
                else: events.append((ev, d))
    except Exception: pass
sse.ready = threading.Event(); t = threading.Thread(target=sse, daemon=True); t.start()
if sse.ready.wait(5):
    s, _ = req("POST", "/api/realtime", {"clientId": sse.cid, "subscriptions": ["smoke_posts"]}, su)
    time.sleep(0.3); req("POST", "/api/collections/smoke_posts/records", {"title": "live"}, su); time.sleep(1)
    check(s in (200, 204) and any(e[0] == "smoke_posts" and e[1].get("action") == "create" for e in events), "realtime (SSE): a create event is pushed")
else: check(False, "realtime (SSE) connects")

# ---- pgvector -----------------------------------------------------------------------------------------------------
s, vc = req("POST", "/api/vectors/collections/smoke_vec", {"dimension": 3, "distance": "cosine"}, su); check(s in (200, 201), "create a vector collection (pgvector)", str(vc)[:150] if s != 200 else "")
docs = [{"id": "x", "vector": [1, 0, 0], "metadata": {"source": "guide"}, "content": "x axis"}, {"id": "y", "vector": [0, 1, 0], "metadata": {"source": "guide"}, "content": "y axis"},
        {"id": "z", "vector": [0, 0, 1], "metadata": {"source": "faq"}, "content": "z axis"}, {"id": "xy", "vector": [1, 1, 0], "metadata": {"source": "faq"}, "content": "x+y"}]
s, _ = req("POST", "/api/vectors/smoke_vec/documents/batch", {"documents": docs}, su); check(s == 200, "insert vector documents in a batch")
s, res = req("POST", "/api/vectors/smoke_vec/documents/search", {"queryVector": [0.9, 0.1, 0], "limit": 3, "includeDistance": True, "includeContent": True}, su)
top = [r["document"]["id"] for r in res.get("results", [])]
check(s == 200 and top == ["x", "xy", "y"] or top[:2] == ["x", "xy"], "cosine nearest neighbours (all documents of a tiny collection are returned)", str(top))
s, res = req("POST", "/api/vectors/smoke_vec/documents/search", {"queryVector": [0.9, 0.1, 0], "limit": 3, "filter": {"source": "faq"}}, su)
check(s == 200 and [r["document"]["id"] for r in res.get("results", [])][0] == "xy", "vector search with a metadata filter", str([r["document"]["id"] for r in res.get("results", [])]))
# a vector field in a normal collection, with its own distance operators
s, vr = req("POST", "/api/collections", {"name": "smoke_members", "type": "base", "listRule": "", "viewRule": "", "createRule": "",
    "fields": [{"name": "name", "type": "text"}, {"name": "embedding", "type": "vector", "dimension": 3, "distance": "cosine"}]}, su)
check(s == 200, "create a collection with a vector field", str(vr)[:150] if s != 200 else "")
for i, v in enumerate([[1, 0, 0], [0, 1, 0], [0.7, 0.7, 0], [0, 0, 1]]): req("POST", "/api/collections/smoke_members/records", {"name": f"m{i}", "embedding": v}, su)
for metric, expect in (("cosine", "m0"), ("l2", "m0"), ("inner_product", "m0"), ("l1", "m0")):
    s, r = req("POST", "/api/collections/smoke_members/records/search", {"field": "embedding", "queryVector": [1, 0.05, 0], "limit": 2, "distance": metric}, su)
    names = [i["name"] for i in r.get("items", [])] if s == 200 else r
    check(s == 200 and names and names[0] == expect, f"record vector search, {metric} distance", str(names))
# a bigger set: 1000 vectors of dimension 384 in a vector collection, ranked search
import random
random.seed(1)
req("POST", "/api/vectors/collections/smoke_vec384", {"dimension": 384, "distance": "cosine"}, su)
vecs = [[random.gauss(0, 1) for _ in range(384)] for _ in range(1000)]
for k in range(0, 1000, 250):
    s, _ = req("POST", "/api/vectors/smoke_vec384/documents/batch", {"documents": [{"id": f"d{k+j}", "vector": v} for j, v in enumerate(vecs[k:k + 250])]}, su)
t0 = time.time(); s, res = req("POST", "/api/vectors/smoke_vec384/documents/search", {"queryVector": vecs[417], "limit": 3}, su); dt = time.time() - t0
check(s == 200 and res["results"][0]["document"]["id"] == "d417", "1000 x 384 dimensions: the exact vector is found first", f"({dt*1000:.0f} ms)")
req("DELETE", "/api/vectors/collections/smoke_vec384", token=su)

# ---- storage, S3 --------------------------------------------------------------------------------------------------
body, hdr = multipart({}, {"file": ("smoke.txt", b"hello s3", "text/plain")})
s, o = req("POST", "/api/storage/objects", raw=body, headers=hdr, token=u1)
check(s == 200 and o.get("url"), "upload to the built-in S3 server", str(o)[:120] if s != 200 else "")
if s == 200:
    p = urllib.parse.urlparse(o["url"]); c = http.client.HTTPConnection(p.hostname, p.port); c.request("GET", p.path + "?" + p.query); r = c.getresponse()
    check(r.status == 200 and r.read() == b"hello s3", "download through the presigned link (no token)")

# ---- MCP: notes, memory -------------------------------------------------------------------------------------------
s, tl = req("POST", "/api/mcp", {"jsonrpc": "2.0", "id": 1, "method": "tools/list"}, u1)
names = [t["name"] for t in tl["result"]["tools"]] if s == 200 else []
check(len(names) > 40 and "im_send" in names and "im_call" in names, f"MCP tools/list for a user ({len(names)} tools)")
r, err = mcp(u1, "note_write", {"project": "smoke", "path": "pg/pgvector.md", "content": "# pgvector\nVectors in PostgreSQL #db"}); check(not err, "MCP note_write")
r, err = mcp(u1, "note_read", {"project": "smoke", "path": "pg/pgvector.md"}); check(not err and "Vectors in PostgreSQL" in json.dumps(r), "MCP note_read")
r, err = mcp(u1, "memory_store", {"project": "smoke", "content": "pgvector 18 smoke memory", "tags": ["smoke"]}); check(not err, "MCP memory_store")
r, err = mcp(u1, "memory_search", {"project": "smoke", "query": "pgvector"}); check(not err and "pgvector" in json.dumps(r), "MCP memory_search (keyword fallback without an embedding provider)", json.dumps(r)[:160] if err else "")

# ---- instant messaging --------------------------------------------------------------------------------------------
s, m = req("POST", "/api/im/send", {"peer": "smoke2@example.com", "body": "hello 👋", "clientId": "smoke-" + uuid.uuid4().hex[:8]}, u1)
check(s == 200 and m.get("seq"), "IM: send a message")
s, un = req("GET", "/api/im/unread", token=u2); check(s == 200 and any("hello" in x["body"] for g in un["items"] for x in g["messages"]), "IM: the message is in the inbox of the recipient")
s, sy = req("GET", "/api/im/sync", token=u2); check(s == 200 and "cursor" in sy, "IM: sync cursor (a Postgres sequence)")

# ---- logs, settings, cleanup ----------------------------------------------------------------------------------------
s, lg = req("GET", "/api/logs?perPage=1", token=su); check(s == 200, "request logs are stored and listed")
s, st = req("GET", "/api/settings", token=su); check(s == 200, "settings")
for n in ("smoke_comments", "smoke_posts", "smoke_members"): req("DELETE", f"/api/collections/{n}", token=su)
req("DELETE", "/api/vectors/collections/smoke_vec", token=su)
print(f"\n{ok} passed, {bad} failed"); sys.exit(1 if bad else 0)
