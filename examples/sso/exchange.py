#!/usr/bin/env python3
"""Server side of a single sign-on: a BosBase token (and optionally a personal API key) for a user of your system.
The application key (bbsso_...) is a server secret: never put it in a browser or an app.

  BOSBASE_URL=https://your-bosbase.example.com BOSBASE_SSO_KEY=bbsso_... python3 exchange.py user-42 alice@example.com Alice [api-key-name]
"""
import json, os, sys, urllib.request

external_id, email, name = sys.argv[1:4]
body = {"externalId": external_id, "email": email, "name": name}
if len(sys.argv) > 4:
    body["apiKey"] = sys.argv[4]
req = urllib.request.Request(
    os.environ["BOSBASE_URL"].rstrip("/") + "/api/sso/token", data=json.dumps(body).encode(), method="POST",
    headers={"Content-Type": "application/json", "Authorization": "Bearer " + os.environ["BOSBASE_SSO_KEY"]})
out = json.load(urllib.request.urlopen(req))
print({"userId": out["record"]["id"], "created": out["created"], "token": out["token"][:20] + "…", "expires": out["tokenExpiresAt"], "apiKey": out.get("apiKey")})
