#!/usr/bin/env node
// The call switches: run against a server and say what it was started with.
//   AUDIO=true VIDEO=false BASE=http://127.0.0.1:8099 node calls-switches.mjs
const BASE = (process.env.BASE || "http://127.0.0.1:8099").replace(/\/+$/, "");
const AUDIO = process.env.AUDIO === "true", VIDEO = process.env.VIDEO === "true";
const PW = "Passw0rd!234", run = Math.random().toString(36).slice(2, 8);
let pass = 0, fail = 0;
const check = (ok, what, extra = "") => { ok ? pass++ : fail++; console.log(`${ok ? "PASS" : "FAIL"}  ${what}${!ok && extra ? "  " + String(extra).slice(0, 300) : ""}`); };
const api = async (method, path, token, body) => {
  const r = await fetch(BASE + path, { method, headers: { "Content-Type": "application/json", ...(token ? { Authorization: token } : {}) }, body: body ? JSON.stringify(body) : undefined });
  let data = null; try { data = await r.json(); } catch { /* none */ }
  return { status: r.status, data };
};
const mkUser = async (n) => {
  const email = `call-${n}-${run}@example.com`;
  const c = await api("POST", "/api/collections/users/records", null, { email, password: PW, passwordConfirm: PW, name: n });
  const l = await api("POST", "/api/collections/users/auth-with-password", null, { identity: email, password: PW });
  return { id: c.data.id, token: l.data.token };
};
const a = await mkUser("a"), b = await mkUser("b");
const cfg = (await api("GET", "/api/im/calls/config", a.token)).data;
check(cfg.audio === AUDIO && cfg.video === VIDEO, "config reports the switches", JSON.stringify(cfg));
if (!AUDIO && !VIDEO) check(cfg.iceServers.length === 0, "no ICE / TURN servers while calls are off", JSON.stringify(cfg));
for (const [media, on] of [["audio", AUDIO], ["video", VIDEO]]) {
  const r = await api("POST", "/api/im/calls", a.token, { peer: b.id, media, sid: "s" });
  check(on ? r.status === 200 : r.status === 403 && /not enabled/.test(r.data.message), `${media} call ${on ? "starts" : "is refused"}`, JSON.stringify(r));
  const viaMcp = await api("POST", "/api/mcp", a.token, { jsonrpc: "2.0", id: 1, method: "tools/call", params: { name: "im_call", arguments: { action: "start", peer: b.id, media } } });
  if (!on) check(viaMcp.data.result.isError && /not enabled/.test(viaMcp.data.result.content[0].text), `${media} call is refused over MCP too`, JSON.stringify(viaMcp.data));
  if (on) await api("POST", `/api/im/calls/${r.data.id}/end`, a.token, {});
}
console.log(`\n${pass} passed, ${fail} failed`);
process.exit(fail ? 1 : 0);
