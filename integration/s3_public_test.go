package integration

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// publicGet downloads a public URL without any credentials.
func publicGet(t *testing.T, url string, headers map[string]string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b), res.Header
}

func TestS3PublicAccess(t *testing.T) {
	env := newEnv(t, envOptions{s3: true})
	alice, bob := env.newUser("alice"), env.newUser("bob")
	a, b := env.issueKey(alice, "a"), env.issueKey(bob, "b")
	ctx := context.Background()
	base := "http://" + env.S3Addr

	mkBucket(t, a.Client, "alice-site")
	put(t, a.Client, "alice-site", "index.html", []byte("<h1>hello</h1>"))
	put(t, a.Client, "alice-site", "assets/logo.png", []byte("0123456789abcdef"))
	put(t, a.Client, "alice-site", "private/data.txt", []byte("private data"))

	var siteRule string

	t.Run("everything is private until a rule exists", func(t *testing.T) {
		code, _, _ := publicGet(t, base+"/alice-site/index.html", nil)
		expectEqual(t, code, http.StatusForbidden, "private object")
	})

	t.Run("an exact object and a folder can be made public", func(t *testing.T) {
		res := env.do(http.MethodPost, "/api/s3/public", alice.Token, map[string]any{"bucket": "alice-site", "prefix": "index.html"})
		expectStatus(t, res, http.StatusOK)
		siteRule = res.str("id")
		expectEqual(t, res.str("url"), base+"/alice-site/index.html", "public url")
		expectStatus(t, env.do(http.MethodPost, "/api/s3/public", alice.Token, map[string]any{"bucket": "alice-site", "prefix": "assets/"}), http.StatusOK)

		code, body, h := publicGet(t, base+"/alice-site/index.html", nil)
		expectEqual(t, code, http.StatusOK, "public object")
		expectEqual(t, body, "<h1>hello</h1>", "body")
		expect(t, h.Get("ETag") != "", "ETag header is missing")
		code, body, _ = publicGet(t, base+"/alice-site/assets/logo.png", map[string]string{"Range": "bytes=2-5"})
		expectEqual(t, code, http.StatusPartialContent, "range request")
		expectEqual(t, body, "2345", "range body")

		// HEAD
		req, _ := http.NewRequest(http.MethodHead, base+"/alice-site/index.html", nil)
		res2, err := http.DefaultClient.Do(req)
		expect(t, err == nil, "HEAD: %v", err)
		expectEqual(t, res2.StatusCode, http.StatusOK, "HEAD")
		res2.Body.Close()

		// idempotent
		again := env.do(http.MethodPost, "/api/s3/public", alice.Token, map[string]any{"bucket": "alice-site", "prefix": "index.html"})
		expectStatus(t, again, http.StatusOK)
		expectEqual(t, again.str("id"), siteRule, "same rule")
	})

	t.Run("public access is read-only and limited to the rules", func(t *testing.T) {
		code, _, _ := publicGet(t, base+"/alice-site/private/data.txt", nil)
		expectEqual(t, code, http.StatusForbidden, "object outside the rules")
		code, _, _ = publicGet(t, base+"/alice-site/index.html.bak", nil)
		expect(t, code >= 400, "a key that only starts like the rule answered %d", code)
		for _, p := range []string{"/alice-site", "/alice-site?list-type=2", "/alice-site/assets/", "/", "/alice-site?acl", "/alice-site?policy"} {
			code, body, _ := publicGet(t, base+p, nil)
			expect(t, code >= 400 && !strings.Contains(body, "logo.png"), "public listing %s answered %d %s", p, code, body)
		}
		for _, m := range []string{http.MethodPut, http.MethodDelete, http.MethodPost} {
			code, _ := anonStatus(t, m, base+"/alice-site/index.html", "pwned")
			expect(t, code >= 400, "anonymous %s on a public object answered %d", m, code)
			code, _ = anonStatus(t, m, base+"/alice-site/assets/new.txt", "pwned")
			expect(t, code >= 400, "anonymous %s in a public folder answered %d", m, code)
		}
		expectEqual(t, string(get(t, a.Client, "alice-site", "index.html")), "<h1>hello</h1>", "object untouched")
		// path tricks
		for _, p := range []string{"/alice-site/assets/../private/data.txt", "/alice-site/assets/%2e%2e/private/data.txt", "/alice-site/assets%2f..%2fprivate/data.txt"} {
			code, body, _ := publicGet(t, base+p, nil)
			expect(t, !strings.Contains(body, "private data"), "path trick %s leaked data (%d)", p, code)
		}
	})

	t.Run("new and changed objects follow the rules", func(t *testing.T) {
		put(t, a.Client, "alice-site", "assets/new.css", []byte("body{}"))
		code, body, _ := publicGet(t, base+"/alice-site/assets/new.css", nil)
		expectEqual(t, code, http.StatusOK, "new file in a public folder")
		expectEqual(t, body, "body{}", "new file body")
		put(t, a.Client, "alice-site", "index.html", []byte("<h1>v2</h1>"))
		_, body, _ = publicGet(t, base+"/alice-site/index.html", nil)
		expectEqual(t, body, "<h1>v2</h1>", "overwritten public object")
	})

	t.Run("other users can't publish or unpublish what isn't theirs", func(t *testing.T) {
		res := env.do(http.MethodPost, "/api/s3/public", bob.Token, map[string]any{"bucket": "alice-site", "prefix": "private/data.txt"})
		expectStatus(t, res, http.StatusNotFound)
		code, _, _ := publicGet(t, base+"/alice-site/private/data.txt", nil)
		expectEqual(t, code, http.StatusForbidden, "still private")
		expectStatus(t, env.do(http.MethodDelete, "/api/s3/public/"+siteRule, bob.Token, nil), http.StatusNotFound)
		code, _, _ = publicGet(t, base+"/alice-site/index.html", nil)
		expectEqual(t, code, http.StatusOK, "bob can't unpublish")
		list := env.do(http.MethodGet, "/api/s3/public", bob.Token, nil)
		expectEqual(t, len(list.list("items")), 0, "bob sees no rule of alice")
		expectStatus(t, env.do(http.MethodPost, "/api/s3/public", bob.Token, map[string]any{"bucket": "nope"}), http.StatusNotFound)
		expectStatus(t, env.do(http.MethodPost, "/api/s3/public", "", map[string]any{"bucket": "alice-site"}), http.StatusUnauthorized)
		// the default bucket is shared: only the own namespace
		expectStatus(t, env.do(http.MethodPost, "/api/s3/public", bob.Token, map[string]any{"bucket": "bosbase", "prefix": "u/" + alice.Id + "/x"}), http.StatusForbidden)
		expectStatus(t, env.do(http.MethodPost, "/api/s3/public", bob.Token, map[string]any{"bucket": "bosbase", "prefix": ""}), http.StatusForbidden)
		_ = b
	})

	t.Run("invalid prefixes are refused", func(t *testing.T) {
		for _, p := range []string{"a*", "a?b", "../x", "a/../b", "/abs", "a//b", "a\"b", strings.Repeat("x", 1100)} {
			expectStatus(t, env.do(http.MethodPost, "/api/s3/public", alice.Token, map[string]any{"bucket": "alice-site", "prefix": p}), http.StatusBadRequest)
		}
	})

	t.Run("the S3 API still can't set a public policy", func(t *testing.T) {
		policy := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::alice-site/private/*"}]}`
		_, err := a.Client.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{Bucket: aws.String("alice-site"), Policy: aws.String(policy)})
		expectS3Error(t, err, "MalformedPolicy")
		code, _, _ := publicGet(t, base+"/alice-site/private/data.txt", nil)
		expectEqual(t, code, http.StatusForbidden, "private data")
	})

	t.Run("files of the storage API: publish and unpublish by file id", func(t *testing.T) {
		up := upload(env, alice.Token, map[string]any{"filename": "photo.txt", "text": "public photo", "prefix": "pub"})
		expectStatus(t, up, http.StatusOK)
		id := up.str("id")
		key := up.str("key")
		expect(t, strings.HasPrefix(key, "u/"+alice.Id+"/pub/"), "key %s", key)

		code, _, _ := publicGet(t, base+"/bosbase/"+key, nil)
		expectEqual(t, code, http.StatusForbidden, "private by default")

		res := env.do(http.MethodPost, "/api/s3/public", alice.Token, map[string]any{"objectId": id})
		expectStatus(t, res, http.StatusOK)
		expectEqual(t, res.str("url"), base+"/bosbase/"+key, "url")
		code, body, _ := publicGet(t, base+"/bosbase/"+key, nil)
		expectEqual(t, code, http.StatusOK, "public file")
		expectEqual(t, body, "public photo", "public file body")
		// the other files of alice and the files of bob stay private
		other := upload(env, alice.Token, map[string]any{"filename": "other.txt", "text": "other", "prefix": "pub"})
		code, _, _ = publicGet(t, base+"/bosbase/"+other.str("key"), nil)
		expectEqual(t, code, http.StatusForbidden, "another file of alice")

		// bob can't publish alice's file
		expectStatus(t, env.do(http.MethodPost, "/api/s3/public", bob.Token, map[string]any{"objectId": id}), http.StatusNotFound)

		// a user can publish a folder of its namespace
		expectStatus(t, env.do(http.MethodPost, "/api/s3/public", alice.Token, map[string]any{"bucket": "bosbase", "prefix": "u/" + alice.Id + "/shared/"}), http.StatusOK)
		sh := upload(env, alice.Token, map[string]any{"filename": "s.txt", "text": "in folder", "key": "shared/s.txt"})
		expectStatus(t, sh, http.StatusOK)
		code, body, _ = publicGet(t, base+"/bosbase/u/"+alice.Id+"/shared/s.txt", nil)
		expectEqual(t, code, http.StatusOK, "public folder of the shared bucket")
		expectEqual(t, body, "in folder", "folder body")
		code, _, _ = publicGet(t, base+"/bosbase/u/"+bob.Id+"/shared/s.txt", nil)
		expect(t, code >= 400, "bob's namespace answered %d", code)

		// unpublish
		expectStatus(t, env.do(http.MethodDelete, "/api/s3/public/"+res.str("id"), alice.Token, nil), http.StatusNoContent)
		code, _, _ = publicGet(t, base+"/bosbase/"+key, nil)
		expectEqual(t, code, http.StatusForbidden, "private again")
	})

	t.Run("the MCP tool makes files public and private", func(t *testing.T) {
		list := env.do(http.MethodPost, "/api/mcp", alice.Token, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
		expect(t, strings.Contains(string(list.Raw), `"s3_public_access"`), "tool must be listed")

		up, isErr, text := env.mcp(alice.Token, "storage_upload", map[string]any{"filename": "cdn.txt", "text": "from mcp", "prefix": "cdn"})
		expect(t, !isErr, "upload: %s", text)
		id, key := fmt.Sprint(up["id"]), fmt.Sprint(up["key"])
		pub, isErr, text := env.mcp(alice.Token, "s3_public_access", map[string]any{"action": "make_public", "objectId": id})
		expect(t, !isErr, "make_public: %s", text)
		expectEqual(t, fmt.Sprint(pub["url"]), base+"/bosbase/"+key, "url")
		code, body, _ := publicGet(t, base+"/bosbase/"+key, nil)
		expectEqual(t, code, http.StatusOK, "public via mcp")
		expectEqual(t, body, "from mcp", "body")

		ls, isErr, text := env.mcp(alice.Token, "s3_public_access", map[string]any{"action": "list"})
		expect(t, !isErr && strings.Contains(text, key), "list: %s", text)
		_ = ls

		// bob's agent can't touch it
		_, isErr, _ = env.mcp(bob.Token, "s3_public_access", map[string]any{"action": "make_public", "objectId": id})
		expect(t, isErr, "bob published alice's file")
		_, isErr, _ = env.mcp(bob.Token, "s3_public_access", map[string]any{"action": "make_private", "objectId": id})
		expect(t, isErr, "bob unpublished alice's file")
		code, _, _ = publicGet(t, base+"/bosbase/"+key, nil)
		expectEqual(t, code, http.StatusOK, "still public")

		_, isErr, text = env.mcp(alice.Token, "s3_public_access", map[string]any{"action": "make_private", "objectId": id})
		expect(t, !isErr, "make_private: %s", text)
		code, _, _ = publicGet(t, base+"/bosbase/"+key, nil)
		expectEqual(t, code, http.StatusForbidden, "private again via mcp")

		_, isErr, _ = env.mcp(alice.Token, "s3_public_access", map[string]any{"action": "make_private", "bucket": "alice-site", "prefix": "nothing"})
		expect(t, isErr, "unknown rule must fail")

		// buckets owned by the user, by bucket and prefix
		_, isErr, text = env.mcp(alice.Token, "s3_public_access", map[string]any{"action": "make_public", "bucket": "alice-site", "prefix": "private/"})
		expect(t, !isErr, "folder: %s", text)
		code, _, _ = publicGet(t, base+"/alice-site/private/data.txt", nil)
		expectEqual(t, code, http.StatusOK, "folder public via mcp")
		_, isErr, text = env.mcp(alice.Token, "s3_public_access", map[string]any{"action": "make_private", "bucket": "alice-site", "prefix": "private/"})
		expect(t, !isErr, "make_private by prefix: %s", text)
		code, _, _ = publicGet(t, base+"/alice-site/private/data.txt", nil)
		expectEqual(t, code, http.StatusForbidden, "folder private again")
	})

	t.Run("a superuser manages all the rules", func(t *testing.T) {
		all := env.do(http.MethodGet, "/api/s3/public?all=true", env.Super.Token, nil)
		expectStatus(t, all, http.StatusOK)
		expect(t, len(all.list("items")) >= 2, "superuser must see the rules of alice: %s", all)
		res := env.do(http.MethodPost, "/api/s3/public", env.Super.Token, map[string]any{"bucket": "alice-site", "prefix": "private/data.txt"})
		expectStatus(t, res, http.StatusOK)
		code, _, _ := publicGet(t, base+"/alice-site/private/data.txt", nil)
		expectEqual(t, code, http.StatusOK, "published by a superuser")
		expectStatus(t, env.do(http.MethodDelete, "/api/s3/public/"+res.str("id"), env.Super.Token, nil), http.StatusNoContent)
		code, _, _ = publicGet(t, base+"/alice-site/private/data.txt", nil)
		expectEqual(t, code, http.StatusForbidden, "unpublished by a superuser")
	})

	t.Run("rules survive a restart of the S3 server", func(t *testing.T) {
		env.restartS3()
		code, _, _ := publicGet(t, base+"/alice-site/index.html", nil)
		expectEqual(t, code, http.StatusOK, "public after restart")
		code, _, _ = publicGet(t, base+"/alice-site/private/data.txt", nil)
		expectEqual(t, code, http.StatusForbidden, "private after restart")
	})

	t.Run("a bucket re-created by somebody else doesn't inherit the rules", func(t *testing.T) {
		// delete alice's bucket content and bucket, bob creates the same name
		for _, k := range listAll(t, a.Client, "alice-site", "") {
			_, err := a.Client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("alice-site"), Key: aws.String(k)})
			expect(t, err == nil, "delete %s: %v", k, err)
		}
		_, err := a.Client.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: aws.String("alice-site")})
		expect(t, err == nil, "delete bucket: %v", err)
		mkBucket(t, b.Client, "alice-site")
		put(t, b.Client, "alice-site", "index.html", []byte("bob's page"))
		put(t, b.Client, "alice-site", "assets/secret.txt", []byte("bob secret"))
		// the rules of alice are applied again on the next sync (restart)
		env.restartS3()
		code, body, _ := publicGet(t, base+"/alice-site/index.html", nil)
		expect(t, code >= 400 && !strings.Contains(body, "bob's page"), "bob's bucket inherited the rule: %d", code)
		code, body, _ = publicGet(t, base+"/alice-site/assets/secret.txt", nil)
		expect(t, code >= 400 && !strings.Contains(body, "bob secret"), "bob's folder inherited the rule: %d", code)
	})

	t.Run("deleting a user removes their public rules", func(t *testing.T) {
		carol := env.newUser("carol")
		c := env.issueKey(carol, "c")
		mkBucket(t, c.Client, "carol-pub")
		put(t, c.Client, "carol-pub", "a.txt", []byte("carol"))
		expectStatus(t, env.do(http.MethodPost, "/api/s3/public", carol.Token, map[string]any{"bucket": "carol-pub", "prefix": "a.txt"}), http.StatusOK)
		code, _, _ := publicGet(t, base+"/carol-pub/a.txt", nil)
		expectEqual(t, code, http.StatusOK, "carol's public file")
		rec, err := env.app.FindRecordById("users", carol.Id)
		expect(t, err == nil, "find carol: %v", err)
		expect(t, env.app.Delete(rec) == nil, "delete carol")
		code, _, _ = publicGet(t, base+"/carol-pub/a.txt", nil)
		expect(t, code >= 400, "public file of a deleted user answered %d", code)
	})
}
