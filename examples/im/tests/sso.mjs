#!/usr/bin/env node
// Single sign-on check (external applications). Start the server with BOSBASE_ALLOW_PRIVATE_UPSTREAMS=true (the test
// serves its own JWKS on the loopback interface) and give the superuser:
//   BASE=http://127.0.0.1:8099 ADMIN_EMAIL=admin@example.com ADMIN_PASSWORD='Admin12345!' node sso.mjs
import crypto from "node:crypto";
import http from "node:http";

const BASE = (process.env.BASE || "http://127.0.0.1:8099").replace(/\/+$/, "");
let pass = 0, fail = 0;
const check = (ok, name, extra = "") => { ok ? pass++ : fail++; console.log(`${ok ? "PASS" : "FAIL"}  ${name}${extra && !ok ? "  " + extra : ""}`); };
async function api(method, path, token, body, headers = {}) {
  const r = await fetch(BASE + path, { method, headers: { "Content-Type": "application/json", ...(token ? { Authorization: token } : {}), ...headers }, body: body ? JSON.stringify(body) : undefined });
  let data = null; try { data = await r.json(); } catch { /* none */ }
  return { status: r.status, data };
}
const b64u = (b) => Buffer.from(b).toString("base64url");
// the server caches the keys of a provider by its URL and fetches them again at most every few seconds
const JWKS = "http://127.0.0.1:9921/jwks?run=" + Date.now().toString(36);
function sign(alg, key, claims, kid = "k1") {
  const head = b64u(JSON.stringify({ alg, typ: "JWT", kid })), pay = b64u(JSON.stringify(claims)), data = `${head}.${pay}`;
  let sig;
  if (alg === "RS256") sig = crypto.sign("sha256", Buffer.from(data), key);
  else if (alg === "ES256") sig = crypto.sign("sha256", Buffer.from(data), { key, dsaEncoding: "ieee-p1363" });
  else sig = crypto.createHmac("sha256", key).update(data).digest();
  return `${data}.${b64u(sig)}`;
}

const admin = (await api("POST", "/api/collections/_superusers/auth-with-password", null, { identity: process.env.ADMIN_EMAIL || "admin@example.com", password: process.env.ADMIN_PASSWORD || "Admin12345!" })).data.token;
const rsa = crypto.generateKeyPairSync("rsa", { modulusLength: 2048 }), ec = crypto.generateKeyPairSync("ec", { namedCurve: "P-256" });
const rsa2 = crypto.generateKeyPairSync("rsa", { modulusLength: 2048 });
let jwks = { keys: [{ ...rsa.publicKey.export({ format: "jwk" }), kid: "k1", use: "sig" }, { ...ec.publicKey.export({ format: "jwk" }), kid: "e1", use: "sig" }] };
const idp = http.createServer((req, res) => { res.setHeader("Content-Type", "application/json"); res.end(JSON.stringify(jwks)); }).listen(9921, "127.0.0.1");
const now = Math.floor(Date.now() / 1000);
// emails of this run only: the server must not find a user with the same address from another test or an earlier run
const mail = (name) => `${name}-${Date.now().toString(36)}@example.com`;
const emails = Object.fromEntries(["dora", "other", "erin", "new", "Carol", "ed", "hs", "rot"].map((n) => [n, mail(n)]));
const claims = (o = {}) => ({ iss: "https://idp.example", aud: "bosbase", sub: "ext-1", email: emails.Carol, email_verified: true, name: "Carol", iat: now, exp: now + 600, ...o });

try {
  // ---- administration
  check((await api("GET", "/api/sso/apps")).status === 401, "the applications are for superusers only");
  const bad = await api("POST", "/api/sso/apps", admin, { name: "x", jwksUrl: "http://127.0.0.1:9921/jwks" });
  check(bad.status === 400, "a JWKS without issuer or audience is refused", String(bad.status));
  const none = await api("POST", "/api/sso/apps", admin, { name: "none", apiKey: false });
  check(none.status === 400, "an application with no way to sign in is refused");
  const shop = await api("POST", "/api/sso/apps", admin, { name: "shop-" + now, collection: "users" });
  check(shop.status === 200 && shop.data.apiKey?.startsWith("bbsso_") && shop.data.hasKey, "a superuser registers an application and gets the key once", JSON.stringify(shop.data));
  const KEY = shop.data.apiKey;
  check(!JSON.stringify((await api("GET", "/api/sso/apps", admin)).data).includes(KEY), "the key is never listed again");

  // ---- server to server
  const t1 = await api("POST", "/api/sso/token", null, { externalId: "u-100", email: emails.dora, name: "Dora" }, { Authorization: "Bearer " + KEY });
  check(t1.status === 200 && t1.data.created === true && t1.data.token && t1.data.email === emails.dora, "first sign-in creates the user", JSON.stringify(t1.data));
  const me = await api("POST", "/api/collections/users/auth-refresh", t1.data.token);
  check(me.status === 200 && me.data.record.id === t1.data.record.id, "the token works with BosBase (auth-refresh)");
  const im = await api("GET", "/api/im/conversations", t1.data.token);
  check(im.status === 200, "the token works with the chat API");
  const t2 = await api("POST", "/api/sso/token", null, { externalId: "u-100", email: emails.other, name: "Dora D." }, { Authorization: "Bearer " + KEY });
  check(t2.status === 200 && t2.data.created === false && t2.data.record.id === t1.data.record.id, "the same external id is the same user (the email of a link is not changed)");
  check(t2.data.record.name === "Dora D." && t2.data.email === emails.dora, "the name follows the application, the email does not");
  const short = await api("POST", "/api/sso/token", null, { externalId: "u-100", tokenSeconds: 120 }, { Authorization: "Bearer " + KEY });
  const exp = JSON.parse(Buffer.from(short.data.token.split(".")[1], "base64url")).exp;
  check(exp - now <= 130, "the caller can ask for a shorter token", String(exp - now));
  check((await api("POST", "/api/sso/token", null, { externalId: "u-100", tokenSeconds: 999999 }, { Authorization: "Bearer " + KEY })).status === 200, "a longer ask is capped, not refused");
  check((await api("POST", "/api/sso/token", null, { externalId: "u-100" }, { Authorization: "Bearer bbsso_wrong" })).status === 401, "a wrong key is refused");
  check((await api("POST", "/api/sso/token", null, { externalId: "u-100" })).status === 400, "no credentials is a bad request");

  // an existing user with the same email is not taken over
  const reg = await api("POST", "/api/admin/users", admin, { email: emails.erin, password: "Passw0rd!234", passwordConfirm: "Passw0rd!234", name: "Erin" });
  const clash = await api("POST", "/api/sso/token", null, { externalId: "u-200", email: emails.erin }, { Authorization: "Bearer " + KEY });
  check(clash.status === 409, "an existing BosBase user is not taken over (409)", String(clash.status));
  const link = await api("PATCH", `/api/sso/apps/${shop.data.id}`, admin, { linkExisting: true });
  check(link.status === 200 && link.data.linkExisting, "linkExisting can be turned on");
  const clash2 = await api("POST", "/api/sso/token", null, { externalId: "u-200", email: emails.erin }, { Authorization: "Bearer " + KEY });
  check(clash2.status === 200 && clash2.data.record.id === reg.data.id && clash2.data.created === false, "with linkExisting the existing user is linked");
  const unverified = await api("POST", "/api/sso/token", null, { externalId: "u-201", email: emails.erin, emailVerified: false }, { Authorization: "Bearer " + KEY });
  check(unverified.status === 409, "an unverified email never links an existing user");
  check((await api("GET", `/api/sso/apps/${shop.data.id}/links`, admin)).data.items.length >= 2, "the links can be listed");
  await api("PATCH", `/api/sso/apps/${shop.data.id}`, admin, { allowCreate: false });
  check((await api("POST", "/api/sso/token", null, { externalId: "u-300", email: emails.new }, { Authorization: "Bearer " + KEY })).status === 403, "allowCreate=false refuses unknown users");
  await api("PATCH", `/api/sso/apps/${shop.data.id}`, admin, { allowCreate: true, enabled: false });
  check((await api("POST", "/api/sso/token", null, { externalId: "u-100" }, { Authorization: "Bearer " + KEY })).status === 401, "a disabled application is refused");
  await api("PATCH", `/api/sso/apps/${shop.data.id}`, admin, { enabled: true });
  const rot = await api("POST", `/api/sso/apps/${shop.data.id}/rotate-key`, admin);
  check(rot.status === 200 && rot.data.apiKey !== KEY, "the key can be rotated");
  check((await api("POST", "/api/sso/token", null, { externalId: "u-100" }, { Authorization: "Bearer " + KEY })).status === 401, "the old key stops working");

  // ---- external JWT
  const idpApp = await api("POST", "/api/sso/apps", admin, { name: "idp-" + now, jwksUrl: JWKS, issuer: "https://idp.example", audience: "bosbase", hmacSecret: "s".repeat(40), apiKey: false });
  check(idpApp.status === 200, "an application with a JWKS URL and a shared secret", JSON.stringify(idpApp.data));
  const jwt = (j) => api("POST", "/api/sso/token", null, { app: idpApp.data.name, jwt: j });
  const j1 = await jwt(sign("RS256", rsa.privateKey, claims()));
  check(j1.status === 200 && j1.data.created && j1.data.email === emails.Carol.toLowerCase() && j1.data.record.name === "Carol", "a RS256 JWT signs the user in (created, email lowercased)", JSON.stringify(j1.data));
  check((await jwt(sign("ES256", ec.privateKey, claims({ sub: "ext-2", email: emails.ed }), "e1"))).status === 200, "an ES256 JWT works");
  check((await jwt(sign("HS256", "s".repeat(40), claims({ sub: "ext-3", email: emails.hs })))).status === 200, "an HS256 JWT works with the shared secret");
  const j1b = await jwt(sign("RS256", rsa.privateKey, claims()));
  check(j1b.status === 200 && j1b.data.record.id === j1.data.record.id, "the same sub is the same user");
  check((await jwt(sign("RS256", rsa2.privateKey, claims()))).status === 401, "a JWT signed by another key is refused");
  check((await jwt(sign("RS256", rsa.privateKey, claims({ exp: now - 120 })))).status === 401, "an expired JWT is refused");
  check((await jwt(sign("RS256", rsa.privateKey, claims({ iss: "https://evil" })))).status === 401, "a wrong issuer is refused");
  check((await jwt(sign("RS256", rsa.privateKey, claims({ aud: "other" })))).status === 401, "a wrong audience is refused");
  check((await jwt(sign("RS256", rsa.privateKey, { ...claims(), exp: undefined }))).status === 401, "a JWT without expiry is refused");
  const noneTok = `${b64u(JSON.stringify({ alg: "none", typ: "JWT" }))}.${b64u(JSON.stringify(claims()))}.`;
  check((await jwt(noneTok)).status === 401, "alg none is refused");
  const confusion = sign("HS256", rsa.publicKey.export({ type: "spki", format: "pem" }), claims({ sub: "ext-9" }));
  check((await jwt(confusion)).status === 401, "HS256 signed with the public key (algorithm confusion) is refused");
  const taken = await jwt(sign("RS256", rsa.privateKey, claims({ sub: "ext-5", email: emails.erin })));
  check(taken.status === 409, "a JWT cannot take over an existing user unless linkExisting is on");
  check((await api("POST", "/api/sso/token", null, { app: "nope", jwt: sign("RS256", rsa.privateKey, claims()) })).status === 401, "an unknown application gives the same 401");
  // key rotation of the identity provider: a new kid is fetched on demand
  const fresh = crypto.generateKeyPairSync("rsa", { modulusLength: 2048 });
  jwks = { keys: [...jwks.keys, { ...fresh.publicKey.export({ format: "jwk" }), kid: "k2", use: "sig" }] };
  await new Promise((r) => setTimeout(r, 31000)); // the refetch cooldown
  check((await jwt(sign("RS256", fresh.privateKey, claims({ sub: "ext-6", email: emails.rot }), "k2"))).status === 200, "a new signing key of the provider is picked up");

  // ---- personal API keys: an AI acts as the user
  const withKey = await api("POST", "/api/sso/token", null, { externalId: "u-100", apiKey: "my agent" }, { Authorization: "Bearer " + rot.data.apiKey });
  const UK = withKey.data.apiKey;
  check(withKey.status === 200 && UK?.startsWith("bbu_") && withKey.data.apiKeyInfo.name === "my agent", "the exchange can also return a personal API key of the user", JSON.stringify(withKey.data).slice(0, 300));
  const asUser = await api("GET", "/api/im/conversations", UK);
  check(asUser.status === 200, "the API key works with the chat API");
  const who = await api("POST", "/api/collections/users/auth-refresh", UK);
  check(who.status === 200 && who.data.record.id === withKey.data.record.id, "the API key is that user (auth-refresh answers with the user)");
  const mcp = await fetch(BASE + "/api/mcp", { method: "POST", headers: { "Content-Type": "application/json", Accept: "application/json, text/event-stream", Authorization: "Bearer " + UK }, body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/list" }) });
  check(mcp.status === 200 && /im_send|memory_/.test(await mcp.text()), "the API key works with the MCP server");
  const sent = await api("POST", "/api/im/send", UK, { peer: t1.data.record.id === withKey.data.record.id ? reg.data.id : t1.data.record.id, body: "hello from an AI with an API key" });
  check(sent.status === 200 && sent.data.sender === withKey.data.record.id, "a message sent with the key is sent by the user");
  check((await api("GET", "/api/collections/users/records", "bbu_" + "x".repeat(40))).status !== 500 && (await api("GET", "/api/im/conversations", "bbu_" + "x".repeat(40))).status === 401, "an unknown key is refused");
  check((await api("POST", "/api/api-keys", UK, { name: "child" })).status === 403, "an API key cannot create API keys");
  const mine = await api("POST", "/api/api-keys", withKey.data.token, { name: "from the token", expiresDays: 1 });
  check(mine.status === 200 && mine.data.apiKey.startsWith("bbu_") && mine.data.expires, "a signed in user creates a key with an expiry", JSON.stringify(mine.data));
  const list = await api("GET", "/api/api-keys", withKey.data.token);
  check(list.data.items.length === 2 && !JSON.stringify(list.data).includes(mine.data.apiKey), "the user lists the keys, never the secrets");
  check((await api("GET", "/api/api-keys", admin)).status === 403, "superusers use the admin routes");
  const adminKey = await api("POST", `/api/admin/users/${reg.data.id}/api-keys`, admin, { name: "for erin" });
  check(adminKey.status === 200 && (await api("GET", "/api/im/conversations", adminKey.data.apiKey)).status === 200, "a superuser creates a key for a user");
  check((await api("GET", `/api/admin/users/${reg.data.id}/api-keys`, admin)).data.items.length === 1, "and lists the keys of a user");
  check((await api("DELETE", `/api/api-keys/${adminKey.data.id}`, withKey.data.token)).status === 404, "a user cannot delete the key of another");
  check((await api("DELETE", `/api/api-keys/${mine.data.id}`, withKey.data.token)).status === 204, "a user deletes a key");
  check((await api("GET", "/api/im/conversations", mine.data.apiKey)).status === 401, "a deleted key stops working at once");
  await api("DELETE", `/api/admin/api-keys/${adminKey.data.id}`, admin);
  check((await api("GET", "/api/im/conversations", adminKey.data.apiKey)).status === 401, "a superuser revokes a key");
  await api("DELETE", `/api/collections/users/records/${withKey.data.record.id}`, admin);
  check((await api("GET", "/api/im/conversations", UK)).status === 401, "the keys die with the user");

  // cleanup
  for (const app of (await api("GET", "/api/sso/apps", admin)).data.items) await api("DELETE", `/api/sso/apps/${app.id}`, admin);
  const users = (await api("GET", `/api/collections/users/records?perPage=200&filter=${encodeURIComponent("email~'example.com'")}`, admin)).data.items;
  for (const u of users.filter((u) => /^(dora|carol|ed|hs|rot|erin)@|^sso-/.test(u.email))) await api("DELETE", `/api/collections/users/records/${u.id}`, admin);
} finally { idp.close(); }
console.log(`\n${pass} passed, ${fail} failed`);
process.exit(fail ? 1 : 0);
