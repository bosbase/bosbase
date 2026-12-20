package integration

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func upload(env *testEnv, token string, body map[string]any) *response {
	env.t.Helper()
	return env.do(http.MethodPost, "/api/storage/objects", token, body)
}

func TestBuiltInStorageProvider(t *testing.T) {
	env := newEnv(t, envOptions{s3: true})
	alice := env.newUser("alice")

	t.Run("the built-in S3 is registered as the default shared provider", func(t *testing.T) {
		res := env.do(http.MethodGet, "/api/storage/providers", alice.Token, nil)
		expectStatus(t, res, http.StatusOK)
		items := res.list("items")
		expectEqual(t, len(items), 1, "providers visible to a user")
		p := asMap(items[0])
		expectEqual(t, p["name"], any("bosbase-s3"), "name")
		expectEqual(t, p["bucket"], any("bosbase"), "bucket")
		expectEqual(t, p["isDefault"], any(true), "default")
		expectEqual(t, p["shared"], any(true), "shared")
		expectEqual(t, p["forcePathStyle"], any(true), "path style")
		expect(t, fmt.Sprint(p["endpoint"]) == "http://"+env.S3Addr, "endpoint %v", p["endpoint"])
		// the secrets are never returned
		expect(t, !strings.Contains(string(res.Raw), env.rootSecret()), "the root secret must never be returned: %s", res)
		expect(t, p["secretKeySet"] == true, "secretKeySet")
	})

	t.Run("the provider works (superuser test action)", func(t *testing.T) {
		res := env.do(http.MethodPost, "/api/storage/providers/bosbase-s3/test", env.Super.Token, nil)
		if res.Status != http.StatusOK {
			// the id is required
			list := env.do(http.MethodGet, "/api/storage/providers", env.Super.Token, nil)
			id := asMap(list.list("items")[0])["id"]
			res = env.do(http.MethodPost, fmt.Sprintf("/api/storage/providers/%v/test", id), env.Super.Token, nil)
		}
		expectStatus(t, res, http.StatusOK)
	})

	t.Run("a superuser setting survives a restart, the credentials are refreshed", func(t *testing.T) {
		list := env.do(http.MethodGet, "/api/storage/providers", env.Super.Token, nil)
		id := fmt.Sprint(asMap(list.list("items")[0])["id"])
		expectStatus(t, env.do(http.MethodPatch, "/api/storage/providers/"+id, env.Super.Token, map[string]any{
			"publicUrl": "https://cdn.example.com/bosbase", "enabled": true,
		}), http.StatusOK)

		// stale credentials and endpoint (eg. a changed root key) are repaired by the next start
		_, err := env.app.DB().NewQuery("UPDATE {{_storage_providers}} SET [[endpoint]] = 'http://stale:1', [[secretKey]] = 'plain:stale' WHERE [[id]] = {:id}").Bind(map[string]any{"id": id}).Execute()
		if err != nil {
			t.Fatal(err)
		}
		env.restartS3()

		view := env.do(http.MethodGet, "/api/storage/providers/"+id, env.Super.Token, nil)
		expectStatus(t, view, http.StatusOK)
		expectEqual(t, view.str("publicUrl"), "https://cdn.example.com/bosbase", "the public URL set by the superuser must be kept")
		expect(t, view.str("endpoint") == "http://"+env.S3Addr, "endpoint must be refreshed: %s", view.str("endpoint"))

		up := upload(env, alice.Token, map[string]any{"filename": "after-restart.txt", "text": "works"})
		expectStatus(t, up, http.StatusOK)
	})
}

func (env *testEnv) rootSecret() string {
	res := env.do(http.MethodGet, "/api/s3/root", env.Super.Token, nil)
	return res.str("secretKey")
}

func TestStorageFilesApi(t *testing.T) {
	env := newEnv(t, envOptions{s3: true})
	alice, bob := env.newUser("alice"), env.newUser("bob")

	var aliceFile, bobFile *response

	t.Run("upload text and binary files to the default provider", func(t *testing.T) {
		aliceFile = upload(env, alice.Token, map[string]any{"filename": "notes.txt", "text": "hello from alice", "prefix": "docs", "metadata": map[string]any{"project": "x"}})
		expectStatus(t, aliceFile, http.StatusOK)
		expectEqual(t, aliceFile.str("status"), "uploaded", "status")
		expectEqual(t, aliceFile.str("providerName"), "bosbase-s3", "provider")
		expectEqual(t, aliceFile.str("owner"), alice.Id, "owner")
		expectEqual(t, int(aliceFile.Body["size"].(float64)), len("hello from alice"), "size")
		expect(t, strings.HasPrefix(aliceFile.str("key"), "u/"+alice.Id+"/docs/"), "the key must be inside the space of the user: %s", aliceFile.str("key"))
		expect(t, aliceFile.str("etag") != "", "etag")

		bin := []byte{0, 1, 2, 3, 255, 254, 253}
		res := upload(env, alice.Token, map[string]any{"filename": "bin.dat", "contentBase64": base64.StdEncoding.EncodeToString(bin), "contentType": "application/octet-stream"})
		expectStatus(t, res, http.StatusOK)

		bobFile = upload(env, bob.Token, map[string]any{"filename": "notes.txt", "text": "hello from bob"})
		expectStatus(t, bobFile, http.StatusOK)

		// the file is really in the S3 server, under the user space
		root := env.rootClient()
		out, err := root.GetObject(context.Background(), &s3.GetObjectInput{Bucket: aws.String("bosbase"), Key: aws.String(aliceFile.str("key"))})
		expect(t, err == nil, "the object must exist in the bucket: %v", err)
		body, _ := io.ReadAll(out.Body)
		out.Body.Close()
		expectEqual(t, string(body), "hello from alice", "stored content")
	})

	t.Run("validation", func(t *testing.T) {
		expectStatus(t, upload(env, alice.Token, map[string]any{"text": "no filename"}), http.StatusBadRequest)
		expectStatus(t, upload(env, alice.Token, map[string]any{"filename": "x.txt"}), http.StatusBadRequest)
		expectStatus(t, upload(env, alice.Token, map[string]any{"filename": "x.txt", "contentBase64": "***not base64***"}), http.StatusBadRequest)
		expectStatus(t, upload(env, "", map[string]any{"filename": "x.txt", "text": "x"}), http.StatusUnauthorized)
		expectStatus(t, upload(env, alice.Token, map[string]any{"filename": "x.txt", "text": "x", "provider": "does-not-exist"}), http.StatusNotFound)
	})

	t.Run("users can't overwrite the files of other users with an explicit key", func(t *testing.T) {
		a := upload(env, alice.Token, map[string]any{"filename": "same.txt", "text": "alice's version", "key": "shared/name.txt"})
		expectStatus(t, a, http.StatusOK)
		// bob asks for the very same key, and even tries to point into alice's space
		for _, key := range []string{"shared/name.txt", "u/" + alice.Id + "/shared/name.txt", "../u/" + alice.Id + "/shared/name.txt", "/u/" + alice.Id + "/shared/name.txt"} {
			b := upload(env, bob.Token, map[string]any{"filename": "same.txt", "text": "bob's version", "key": key})
			expectStatus(t, b, http.StatusOK)
			expect(t, strings.HasPrefix(b.str("key"), "u/"+bob.Id+"/"), "bob's key must stay in his space: %q -> %q", key, b.str("key"))
			expect(t, b.str("key") != a.str("key"), "the keys must differ: %q", key)
		}
		// alice's file is untouched
		read := env.do(http.MethodGet, "/api/storage/objects/"+a.str("id")+"/content", alice.Token, nil)
		expectStatus(t, read, http.StatusOK)
		expectEqual(t, read.str("content"), "alice's version", "alice's content")

		// the same through the presigned flow
		pre := env.do(http.MethodPost, "/api/storage/objects/presign", bob.Token, map[string]any{"filename": "x.txt", "key": "u/" + alice.Id + "/shared/name.txt"})
		expectStatus(t, pre, http.StatusOK)
		expect(t, strings.HasPrefix(asMap(pre.Body["object"])["key"].(string), "u/"+bob.Id+"/"), "presigned key must stay in bob's space: %v", asMap(pre.Body["object"])["key"])
		expect(t, strings.Contains(fmt.Sprint(pre.Body["uploadUrl"]), url.PathEscape("u")), "upload url expected")
	})

	t.Run("each user only sees and reaches the own files", func(t *testing.T) {
		aliceList := env.do(http.MethodGet, "/api/storage/objects", alice.Token, nil)
		expectStatus(t, aliceList, http.StatusOK)
		for _, it := range aliceList.list("items") {
			expectEqual(t, asMap(it)["owner"], any(alice.Id), "owner of a listed object")
		}
		expect(t, !strings.Contains(string(aliceList.Raw), bobFile.str("id")), "alice must not see bob's file")
		// ?all=true is for superusers only
		bobAll := env.do(http.MethodGet, "/api/storage/objects?all=true", bob.Token, nil)
		expect(t, !strings.Contains(string(bobAll.Raw), aliceFile.str("id")), "all=true must be ignored for users: %s", bobAll)

		id := aliceFile.str("id")
		for _, c := range []struct{ method, path string }{
			{http.MethodGet, "/api/storage/objects/" + id},
			{http.MethodGet, "/api/storage/objects/" + id + "/content"},
			{http.MethodGet, "/api/storage/objects/" + id + "/download"},
			{http.MethodPut, "/api/storage/objects/" + id},
			{http.MethodPost, "/api/storage/objects/" + id + "/complete"},
			{http.MethodDelete, "/api/storage/objects/" + id},
		} {
			var body any
			if c.method == http.MethodPut {
				body = map[string]any{"text": "hacked"}
			}
			res := env.do(c.method, c.path, bob.Token, body)
			expectEqual(t, res.Status, http.StatusNotFound, "bob "+c.method+" "+c.path)
		}
		// and without credentials
		expectEqual(t, env.do(http.MethodGet, "/api/storage/objects/"+id+"/content", "", nil).Status, http.StatusUnauthorized, "anonymous read")

		// nothing changed
		read := env.do(http.MethodGet, "/api/storage/objects/"+id+"/content", alice.Token, nil)
		expectEqual(t, read.str("content"), "hello from alice", "content after the attacks")
	})

	t.Run("read: text, binary, size limit", func(t *testing.T) {
		res := env.do(http.MethodGet, "/api/storage/objects/"+aliceFile.str("id")+"/content", alice.Token, nil)
		expectStatus(t, res, http.StatusOK)
		expectEqual(t, res.str("encoding"), "utf8", "encoding")
		expectEqual(t, res.str("content"), "hello from alice", "content")

		bin := []byte{0, 1, 2, 255, 254}
		up := upload(env, alice.Token, map[string]any{"filename": "b.bin", "contentBase64": base64.StdEncoding.EncodeToString(bin)})
		res = env.do(http.MethodGet, "/api/storage/objects/"+up.str("id")+"/content", alice.Token, nil)
		expectStatus(t, res, http.StatusOK)
		expectEqual(t, res.str("encoding"), "base64", "encoding")
		decoded, _ := base64.StdEncoding.DecodeString(res.str("content"))
		expectEqual(t, string(decoded), string(bin), "binary content")

		big := upload(env, alice.Token, map[string]any{"filename": "big.txt", "text": strings.Repeat("x", 2000)})
		res = env.do(http.MethodGet, "/api/storage/objects/"+big.str("id")+"/content?maxBytes=1000", alice.Token, nil)
		expectStatus(t, res, http.StatusBadRequest)
		expect(t, strings.Contains(string(res.Raw), "too large"), "unexpected error: %s", res)
		expectStatus(t, env.do(http.MethodGet, "/api/storage/objects/"+big.str("id")+"/content?maxBytes=5000", alice.Token, nil), http.StatusOK)
	})

	t.Run("update: content, name, metadata", func(t *testing.T) {
		id := aliceFile.str("id")
		res := env.do(http.MethodPut, "/api/storage/objects/"+id, alice.Token, map[string]any{"text": "new content, longer", "filename": "renamed.txt", "metadata": map[string]any{"v": 2}})
		expectStatus(t, res, http.StatusOK)
		expectEqual(t, res.str("filename"), "renamed.txt", "filename")
		expectEqual(t, res.str("key"), aliceFile.str("key"), "the key never changes")
		expectEqual(t, int(res.Body["size"].(float64)), len("new content, longer"), "size")
		expect(t, res.str("etag") != aliceFile.str("etag"), "the etag must change")
		expectEqual(t, asMap(res.Body["metadata"])["v"], any(float64(2)), "metadata")

		read := env.do(http.MethodGet, "/api/storage/objects/"+id+"/content", alice.Token, nil)
		expectEqual(t, read.str("content"), "new content, longer", "stored content")

		// metadata or name only: the content is untouched
		only := env.do(http.MethodPut, "/api/storage/objects/"+id, alice.Token, map[string]any{"metadata": map[string]any{"tag": "x"}})
		expectStatus(t, only, http.StatusOK)
		expectEqual(t, env.do(http.MethodGet, "/api/storage/objects/"+id+"/content", alice.Token, nil).str("content"), "new content, longer", "content after a metadata update")

		// replacing with binary data
		bin := env.do(http.MethodPut, "/api/storage/objects/"+id, alice.Token, map[string]any{"contentBase64": base64.StdEncoding.EncodeToString([]byte{9, 8, 7}), "contentType": "application/octet-stream"})
		expectStatus(t, bin, http.StatusOK)
		expectEqual(t, bin.str("contentType"), "application/octet-stream", "content type")

		// invalid updates
		expectStatus(t, env.do(http.MethodPut, "/api/storage/objects/"+id, alice.Token, map[string]any{}), http.StatusBadRequest)
		expectStatus(t, env.do(http.MethodPut, "/api/storage/objects/"+id, alice.Token, map[string]any{"contentType": "text/plain"}), http.StatusBadRequest)
		expectStatus(t, env.do(http.MethodPut, "/api/storage/objects/"+id, alice.Token, map[string]any{"contentBase64": "***"}), http.StatusBadRequest)
		expectStatus(t, env.do(http.MethodPut, "/api/storage/objects/missing-id", alice.Token, map[string]any{"text": "x"}), http.StatusNotFound)
	})

	t.Run("download and presigned download", func(t *testing.T) {
		up := upload(env, alice.Token, map[string]any{"filename": "dl.txt", "text": "download me", "contentType": "text/plain"})
		res := env.do(http.MethodGet, "/api/storage/objects/"+up.str("id")+"/download", alice.Token, nil)
		expectStatus(t, res, http.StatusOK)
		expectEqual(t, string(res.Raw), "download me", "downloaded content")

		view := env.do(http.MethodGet, "/api/storage/objects/"+up.str("id"), alice.Token, nil)
		expectStatus(t, view, http.StatusOK)
		dl := view.str("downloadUrl")
		expect(t, strings.HasPrefix(dl, "http://"+env.S3Addr), "download url %q", dl)
		got, err := http.Get(dl)
		expect(t, err == nil && got.StatusCode == http.StatusOK, "presigned download: %v %v", err, got)
		body, _ := io.ReadAll(got.Body)
		got.Body.Close()
		expectEqual(t, string(body), "download me", "content from the presigned URL")
	})

	t.Run("delete removes the object and keeps the history", func(t *testing.T) {
		up := upload(env, alice.Token, map[string]any{"filename": "gone.txt", "text": "bye"})
		id, key := up.str("id"), up.str("key")
		expectStatus(t, env.do(http.MethodDelete, "/api/storage/objects/"+id, alice.Token, nil), http.StatusNoContent)
		expectStatus(t, env.do(http.MethodDelete, "/api/storage/objects/"+id, alice.Token, nil), http.StatusNoContent) // idempotent

		_, err := env.rootClient().HeadObject(context.Background(), &s3.HeadObjectInput{Bucket: aws.String("bosbase"), Key: aws.String(key)})
		expectS3Error(t, err, "NotFound", "NoSuchKey")

		// hidden from the default listing, kept with includeDeleted, and no longer readable or updatable
		list := env.do(http.MethodGet, "/api/storage/objects", alice.Token, nil)
		expect(t, !strings.Contains(string(list.Raw), id), "a deleted object must not be listed")
		withDeleted := env.do(http.MethodGet, "/api/storage/objects?includeDeleted=true", alice.Token, nil)
		expect(t, strings.Contains(string(withDeleted.Raw), id), "the history must be kept")
		expectStatus(t, env.do(http.MethodGet, "/api/storage/objects/"+id+"/content", alice.Token, nil), http.StatusBadRequest)
		expectStatus(t, env.do(http.MethodPut, "/api/storage/objects/"+id, alice.Token, map[string]any{"text": "zombie"}), http.StatusBadRequest)
	})

	t.Run("listing filters and pagination", func(t *testing.T) {
		carol := env.newUser("carol")
		for i := 0; i < 7; i++ {
			upload(env, carol.Token, map[string]any{"filename": fmt.Sprintf("img%d.png", i), "text": "x", "contentType": "image/png", "prefix": "pics"})
		}
		upload(env, carol.Token, map[string]any{"filename": "doc.pdf", "text": "x", "contentType": "application/pdf", "prefix": "docs"})

		page := env.do(http.MethodGet, "/api/storage/objects?perPage=5&page=2", carol.Token, nil)
		expectEqual(t, int(page.Body["totalItems"].(float64)), 8, "total")
		expectEqual(t, len(page.list("items")), 3, "items on page 2")
		expectEqual(t, int(env.do(http.MethodGet, "/api/storage/objects?contentType=image/", carol.Token, nil).Body["totalItems"].(float64)), 7, "images")
		expectEqual(t, int(env.do(http.MethodGet, "/api/storage/objects?search=doc.pdf", carol.Token, nil).Body["totalItems"].(float64)), 1, "search")
		expectEqual(t, int(env.do(http.MethodGet, "/api/storage/objects?prefix=u/"+carol.Id+"/pics", carol.Token, nil).Body["totalItems"].(float64)), 7, "prefix")
		// a LIKE wildcard in a filter is not interpreted
		expectEqual(t, int(env.do(http.MethodGet, "/api/storage/objects?search=%25", carol.Token, nil).Body["totalItems"].(float64)), 0, "wildcard search")
	})

	t.Run("superusers manage the files of all the users", func(t *testing.T) {
		list := env.do(http.MethodGet, "/api/storage/objects?all=true&perPage=500", env.Super.Token, nil)
		expectStatus(t, list, http.StatusOK)
		expect(t, strings.Contains(string(list.Raw), alice.Id) && strings.Contains(string(list.Raw), bob.Id), "the superuser must see the files of all the users")

		id := bobFile.str("id")
		view := env.do(http.MethodGet, "/api/storage/objects/"+id, env.Super.Token, nil)
		expectStatus(t, view, http.StatusOK)
		expectEqual(t, view.str("owner"), bob.Id, "owner")

		read := env.do(http.MethodGet, "/api/storage/objects/"+id+"/content", env.Super.Token, nil)
		expectEqual(t, read.str("content"), "hello from bob", "superuser reads bob's file")

		upd := env.do(http.MethodPut, "/api/storage/objects/"+id, env.Super.Token, map[string]any{"text": "moderated by admin"})
		expectStatus(t, upd, http.StatusOK)
		expectEqual(t, upd.str("owner"), bob.Id, "the owner doesn't change")
		expectEqual(t, env.do(http.MethodGet, "/api/storage/objects/"+id+"/content", bob.Token, nil).str("content"), "moderated by admin", "bob sees the update")

		expectStatus(t, env.do(http.MethodDelete, "/api/storage/objects/"+id, env.Super.Token, nil), http.StatusNoContent)
		expectStatus(t, env.do(http.MethodGet, "/api/storage/objects/"+id+"/content", bob.Token, nil), http.StatusBadRequest)

		// a superuser upload isn't confined to a user space
		su := upload(env, env.Super.Token, map[string]any{"filename": "site.css", "text": "body{}", "key": "public/site.css"})
		expectStatus(t, su, http.StatusOK)
		expectEqual(t, su.str("key"), "public/site.css", "superuser key")
	})
}

func TestStorageThirdPartyProviders(t *testing.T) {
	env := newEnv(t, envOptions{s3: true})
	alice, bob := env.newUser("alice"), env.newUser("bob")
	// the user providers can't reach private addresses unless explicitly allowed (SSRF protection)
	t.Setenv("BOSBASE_ALLOW_PRIVATE_UPSTREAMS", "true")

	key := env.issueKey(alice, "own-s3")
	mkBucket(t, key.Client, "alice-third-party")

	var providerId string
	t.Run("a user adds a third party S3 provider and uses it as the default", func(t *testing.T) {
		res := env.do(http.MethodPost, "/api/storage/providers", alice.Token, map[string]any{
			"name": "my-s3", "type": "minio", "endpoint": "http://" + env.S3Addr, "region": "us-east-1", "bucket": "alice-third-party",
			"accessKey": key.Access, "secretKey": key.Secret, "forcePathStyle": true, "isDefault": true,
		})
		expectStatus(t, res, http.StatusOK)
		providerId = res.str("id")
		expect(t, !strings.Contains(string(res.Raw), key.Secret), "the secret must never be returned: %s", res)

		test := env.do(http.MethodPost, "/api/storage/providers/"+providerId+"/test", alice.Token, nil)
		expectStatus(t, test, http.StatusOK)

		// the own default provider wins over the shared one
		up := upload(env, alice.Token, map[string]any{"filename": "mine.txt", "text": "stored in my own bucket", "key": "folder/mine.txt"})
		expectStatus(t, up, http.StatusOK)
		expectEqual(t, up.str("providerName"), "my-s3", "provider")
		expectEqual(t, up.str("bucket"), "alice-third-party", "bucket")
		// the key is not namespaced on the provider of the user
		expectEqual(t, up.str("key"), "folder/mine.txt", "key")
		expectEqual(t, string(get(t, key.Client, "alice-third-party", "folder/mine.txt")), "stored in my own bucket", "content in the user's bucket")

		// the shared provider remains available explicitly, and for the other users by default
		shared := upload(env, alice.Token, map[string]any{"filename": "s.txt", "text": "shared", "provider": "bosbase-s3"})
		expectEqual(t, shared.str("providerName"), "bosbase-s3", "explicit provider")
		bobUp := upload(env, bob.Token, map[string]any{"filename": "b.txt", "text": "bob"})
		expectEqual(t, bobUp.str("providerName"), "bosbase-s3", "bob's default")
	})

	t.Run("other users can't see nor use the provider of a user", func(t *testing.T) {
		list := env.do(http.MethodGet, "/api/storage/providers", bob.Token, nil)
		expect(t, !strings.Contains(string(list.Raw), "my-s3"), "bob must not see alice's provider: %s", list)
		res := upload(env, bob.Token, map[string]any{"filename": "x.txt", "text": "x", "provider": "my-s3"})
		expectStatus(t, res, http.StatusNotFound)
		res = upload(env, bob.Token, map[string]any{"filename": "x.txt", "text": "x", "provider": providerId})
		expectStatus(t, res, http.StatusNotFound)
	})

	t.Run("private addresses are refused for the providers of users by default", func(t *testing.T) {
		t.Setenv("BOSBASE_ALLOW_PRIVATE_UPSTREAMS", "false")
		res := env.do(http.MethodPost, "/api/storage/providers/"+providerId+"/test", alice.Token, nil)
		expect(t, res.Status >= 400, "a private upstream must be refused for a user provider: %s", res)
	})

	t.Run("the provider can be disabled and removed, falling back to the built-in one", func(t *testing.T) {
		expectStatus(t, env.do(http.MethodPatch, "/api/storage/providers/"+providerId, alice.Token, map[string]any{"enabled": false}), http.StatusOK)
		up := upload(env, alice.Token, map[string]any{"filename": "fallback.txt", "text": "x"})
		expectEqual(t, up.str("providerName"), "bosbase-s3", "fallback to the built-in provider")

		expectStatus(t, env.do(http.MethodDelete, "/api/storage/providers/"+providerId, alice.Token, nil), http.StatusNoContent)
		up = upload(env, alice.Token, map[string]any{"filename": "fallback2.txt", "text": "x"})
		expectEqual(t, up.str("providerName"), "bosbase-s3", "fallback after the removal")
	})

	t.Run("regular users can't modify or delete the built-in provider", func(t *testing.T) {
		list := env.do(http.MethodGet, "/api/storage/providers", alice.Token, nil)
		var id string
		for _, it := range list.list("items") {
			if asMap(it)["name"] == "bosbase-s3" {
				id = fmt.Sprint(asMap(it)["id"])
			}
		}
		expect(t, id != "", "the built-in provider must be visible")
		for _, c := range []struct {
			method string
			body   any
		}{
			{http.MethodPatch, map[string]any{"enabled": false}},
			{http.MethodPatch, map[string]any{"endpoint": "http://evil.example.com"}},
			{http.MethodDelete, nil},
		} {
			res := env.do(c.method, "/api/storage/providers/"+id, alice.Token, c.body)
			expect(t, res.Status == http.StatusNotFound || res.Status == http.StatusForbidden, "%s on the shared provider must be refused: %s", c.method, res)
		}
		// still works
		expectStatus(t, upload(env, alice.Token, map[string]any{"filename": "still.txt", "text": "ok"}), http.StatusOK)
	})
}

func TestStorageMcpTools(t *testing.T) {
	env := newEnv(t, envOptions{s3: true})
	alice, bob := env.newUser("alice"), env.newUser("bob")

	t.Run("the tools are listed with the file operations", func(t *testing.T) {
		list := env.do(http.MethodPost, "/api/mcp", alice.Token, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
		expectStatus(t, list, http.StatusOK)
		for _, want := range []string{"storage_upload", "storage_objects", "storage_presign_upload", "storage_provider"} {
			expect(t, strings.Contains(string(list.Raw), `"`+want+`"`), "%s must be listed", want)
		}
		for _, action := range []string{"read", "update", "delete", "list"} {
			expect(t, strings.Contains(string(list.Raw), `\"`+action+`\"`) || strings.Contains(string(list.Raw), `"`+action+`"`), "storage_objects action %s must be documented", action)
		}
	})

	t.Run("create, read, update, list and delete a file as an AI agent", func(t *testing.T) {
		up, isErr, text := env.mcp(alice.Token, "storage_upload", map[string]any{"filename": "agent.md", "text": "# Agent notes", "prefix": "agent"})
		expect(t, !isErr, "storage_upload failed: %s", text)
		id := fmt.Sprint(up["id"])
		expect(t, strings.HasPrefix(fmt.Sprint(up["key"]), "u/"+alice.Id+"/agent/"), "key %v", up["key"])
		expectEqual(t, up["source"], any("mcp"), "source")

		read, isErr, text := env.mcp(alice.Token, "storage_objects", map[string]any{"action": "read", "id": id})
		expect(t, !isErr, "read failed: %s", text)
		expectEqual(t, read["content"], any("# Agent notes"), "content")
		expectEqual(t, read["encoding"], any("utf8"), "encoding")

		upd, isErr, text := env.mcp(alice.Token, "storage_objects", map[string]any{"action": "update", "id": id, "text": "# Agent notes\nupdated", "filename": "agent-v2.md"})
		expect(t, !isErr, "update failed: %s", text)
		expectEqual(t, upd["filename"], any("agent-v2.md"), "filename")

		read, _, _ = env.mcp(alice.Token, "storage_objects", map[string]any{"action": "read", "id": id})
		expectEqual(t, read["content"], any("# Agent notes\nupdated"), "updated content")

		list, isErr, text := env.mcp(alice.Token, "storage_objects", map[string]any{"action": "list", "search": "agent-v2"})
		expect(t, !isErr, "list failed: %s", text)
		expectEqual(t, asInt(list["totalItems"]), 1, "listed files")

		get, isErr, text := env.mcp(alice.Token, "storage_objects", map[string]any{"action": "get", "id": id})
		expect(t, !isErr && get["downloadUrl"] != nil, "get must return a download url: %s", text)

		del, isErr, text := env.mcp(alice.Token, "storage_objects", map[string]any{"action": "delete", "id": id})
		expect(t, !isErr && del["deleted"] == true, "delete failed: %s", text)
		_, isErr, _ = env.mcp(alice.Token, "storage_objects", map[string]any{"action": "read", "id": id})
		expect(t, isErr, "reading a deleted file must fail")

		// bad calls are tool errors
		_, isErr, text = env.mcp(alice.Token, "storage_objects", map[string]any{"action": "explode"})
		expect(t, isErr && strings.Contains(text, "action must be one of"), "unexpected: %s", text)
		_, isErr, text = env.mcp(alice.Token, "storage_objects", map[string]any{"action": "read"})
		expect(t, isErr && strings.Contains(text, "id is required"), "unexpected: %s", text)
	})

	t.Run("an agent of another user can't touch the file", func(t *testing.T) {
		up, _, _ := env.mcp(alice.Token, "storage_upload", map[string]any{"filename": "private.txt", "text": "alice secret"})
		id := fmt.Sprint(up["id"])
		for _, args := range []map[string]any{
			{"action": "get", "id": id},
			{"action": "read", "id": id},
			{"action": "update", "id": id, "text": "hacked"},
			{"action": "delete", "id": id},
		} {
			_, isErr, text := env.mcp(bob.Token, "storage_objects", args)
			expect(t, isErr, "bob must not %v: %s", args["action"], text)
		}
		list, _, _ := env.mcp(bob.Token, "storage_objects", map[string]any{"action": "list", "all": true})
		expectEqual(t, asInt(list["totalItems"]), 0, "bob's files (all is ignored for users)")

		read, isErr, _ := env.mcp(alice.Token, "storage_objects", map[string]any{"action": "read", "id": id})
		expect(t, !isErr && read["content"] == "alice secret", "alice's file must be intact: %v", read)
	})

	t.Run("a superuser agent manages every file", func(t *testing.T) {
		up, _, _ := env.mcp(bob.Token, "storage_upload", map[string]any{"filename": "bob.txt", "text": "bob data"})
		id := fmt.Sprint(up["id"])

		list, isErr, text := env.mcp(env.Super.Token, "storage_objects", map[string]any{"action": "list", "all": true, "perPage": 100})
		expect(t, !isErr, "list failed: %s", text)
		expect(t, asInt(list["totalItems"]) >= 2, "the superuser must see the files of all users: %v", list["totalItems"])

		read, isErr, text := env.mcp(env.Super.Token, "storage_objects", map[string]any{"action": "read", "id": id})
		expect(t, !isErr && read["content"] == "bob data", "superuser read: %s", text)
		_, isErr, text = env.mcp(env.Super.Token, "storage_objects", map[string]any{"action": "update", "id": id, "text": "edited"})
		expect(t, !isErr, "superuser update: %s", text)
		_, isErr, text = env.mcp(env.Super.Token, "storage_objects", map[string]any{"action": "delete", "id": id})
		expect(t, !isErr, "superuser delete: %s", text)
	})
}

// The endpoint stored in the built-in provider is the public one (given to the clients and used by the nodes that
// don't run the S3 server), but BosBase must reach the server it runs with its local address: a public endpoint
// behind a proxy or a CDN is not needed (and may be unreachable or restricted) for its own uploads.
func TestBuiltInStorageUsesTheLocalEndpoint(t *testing.T) {
	const public = "https://files.unreachable.invalid"
	env := newEnv(t, envOptions{s3: true, publicEndpoint: public})
	alice := env.newUser("alice")

	t.Run("the provider carries the public endpoint", func(t *testing.T) {
		list := env.do(http.MethodGet, "/api/storage/providers", alice.Token, nil)
		expectStatus(t, list, http.StatusOK)
		expectEqual(t, fmt.Sprint(asMap(list.list("items")[0])["endpoint"]), public, "provider endpoint")
	})

	t.Run("upload, read, update and delete work although the public endpoint can't be reached", func(t *testing.T) {
		up := upload(env, alice.Token, map[string]any{"filename": "local.txt", "text": "through the local endpoint", "prefix": "ep"})
		expectStatus(t, up, http.StatusOK)
		id := up.str("id")

		read := env.do(http.MethodGet, "/api/storage/objects/"+id+"/content", alice.Token, nil)
		expectStatus(t, read, http.StatusOK)
		expectEqual(t, read.str("content"), "through the local endpoint", "content")

		upd := env.do(http.MethodPut, "/api/storage/objects/"+id, alice.Token, map[string]any{"text": "changed"})
		expectStatus(t, upd, http.StatusOK)
		read = env.do(http.MethodGet, "/api/storage/objects/"+id+"/content", alice.Token, nil)
		expectEqual(t, read.str("content"), "changed", "updated content")

		// the data is really in the S3 server
		key := up.str("key")
		got := string(get(t, env.rootClient(), "bosbase", key))
		expectEqual(t, got, "changed", "object in the S3 server")

		expectStatus(t, env.do(http.MethodDelete, "/api/storage/objects/"+id, alice.Token, nil), http.StatusNoContent)
	})

	t.Run("the URLs given to the clients use the public endpoint", func(t *testing.T) {
		up := upload(env, alice.Token, map[string]any{"filename": "url.txt", "text": "x"})
		expectStatus(t, up, http.StatusOK)
		expect(t, strings.HasPrefix(up.str("url"), public+"/bosbase/"), "access url: %s", up.str("url"))
		view := env.do(http.MethodGet, "/api/storage/objects/"+up.str("id"), alice.Token, nil)
		expectStatus(t, view, http.StatusOK)
		expect(t, strings.HasPrefix(view.str("downloadUrl"), public+"/bosbase/"), "download url: %s", view.str("downloadUrl"))

		pre := env.do(http.MethodPost, "/api/storage/objects/presign", alice.Token, map[string]any{"filename": "big.bin"})
		expectStatus(t, pre, http.StatusOK)
		expect(t, strings.HasPrefix(pre.str("uploadUrl"), public+"/bosbase/"), "upload url: %s", pre.str("uploadUrl"))

		pubRule := env.do(http.MethodPost, "/api/s3/public", alice.Token, map[string]any{"objectId": up.str("id")})
		expectStatus(t, pubRule, http.StatusOK)
		expect(t, strings.HasPrefix(pubRule.str("url"), public+"/bosbase/"), "public url: %s", pubRule.str("url"))
	})
}
