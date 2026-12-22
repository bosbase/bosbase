#!/usr/bin/env node
// Server side of a single sign-on: give a user of YOUR system a BosBase token (and optionally a personal API key for an AI).
// The application key (bbsso_...) is a server secret: never put it in a browser or an app.
//
//   BOSBASE_URL=https://your-bosbase.example.com BOSBASE_SSO_KEY=bbsso_... node exchange.mjs user-42 alice@example.com "Alice" [api-key-name]
const [, , externalId, email, name, apiKeyName] = process.argv;
const res = await fetch(`${process.env.BOSBASE_URL}/api/sso/token`, {
  method: "POST",
  headers: { "Content-Type": "application/json", Authorization: `Bearer ${process.env.BOSBASE_SSO_KEY}` },
  body: JSON.stringify({ externalId, email, name, ...(apiKeyName ? { apiKey: apiKeyName } : {}) }),
});
const out = await res.json();
if (!res.ok) { console.error(res.status, out); process.exit(1); }
console.log({ userId: out.record.id, created: out.created, token: out.token.slice(0, 20) + "…", expires: out.tokenExpiresAt, apiKey: out.apiKey });
