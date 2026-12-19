package integration

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// ---------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------

type s3Account struct {
	Id     string
	Access string
	Secret string
	Client *s3.Client
}

func (env *testEnv) s3Client(access, secret string) *s3.Client {
	return s3.NewFromConfig(aws.Config{
		Region:      "us-east-1",
		Credentials: credentials.NewStaticCredentialsProvider(access, secret, ""),
	}, func(o *s3.Options) {
		o.BaseEndpoint = aws.String("http://" + env.S3Addr)
		o.UsePathStyle = true
		o.RetryMaxAttempts = 1
	})
}

// issueKey creates an S3 key for the user with the HTTP API.
func (env *testEnv) issueKey(u *testUser, name string) *s3Account {
	env.t.Helper()
	res := env.do(http.MethodPost, "/api/s3/credentials", u.Token, map[string]any{"name": name})
	expectStatus(env.t, res, http.StatusOK)
	acc := &s3Account{Id: res.str("id"), Access: res.str("accessKey"), Secret: res.str("secretKey")}
	expect(env.t, acc.Access != "" && acc.Secret != "", "missing keys: %s", res)
	acc.Client = env.s3Client(acc.Access, acc.Secret)
	return acc
}

func (env *testEnv) rootClient() *s3.Client {
	res := env.do(http.MethodGet, "/api/s3/root", env.Super.Token, nil)
	expectStatus(env.t, res, http.StatusOK)
	return env.s3Client(res.str("accessKey"), res.str("secretKey"))
}

func s3Code(err error) string {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		return apiErr.ErrorCode()
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

func expectS3Error(t testing.TB, err error, codes ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected the S3 error %v, got none", codes)
	}
	got := s3Code(err)
	for _, c := range codes {
		if got == c {
			return
		}
	}
	t.Fatalf("expected the S3 error %v, got %q (%v)", codes, got, err)
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func put(t testing.TB, c *s3.Client, bucket, key string, data []byte) {
	t.Helper()
	_, err := c.PutObject(context.Background(), &s3.PutObjectInput{Bucket: &bucket, Key: &key, Body: bytes.NewReader(data)})
	if err != nil {
		t.Fatalf("PutObject %s/%s: %v", bucket, key, err)
	}
}

func get(t testing.TB, c *s3.Client, bucket, key string) []byte {
	t.Helper()
	out, err := c.GetObject(context.Background(), &s3.GetObjectInput{Bucket: &bucket, Key: &key})
	if err != nil {
		t.Fatalf("GetObject %s/%s: %v", bucket, key, err)
	}
	defer out.Body.Close()
	data, err := io.ReadAll(out.Body)
	if err != nil {
		t.Fatalf("read %s/%s: %v", bucket, key, err)
	}
	return data
}

func mkBucket(t testing.TB, c *s3.Client, bucket string) {
	t.Helper()
	if _, err := c.CreateBucket(context.Background(), &s3.CreateBucketInput{Bucket: &bucket}); err != nil {
		t.Fatalf("CreateBucket %s: %v", bucket, err)
	}
}

func listAll(t testing.TB, c *s3.Client, bucket, prefix string) []string {
	t.Helper()
	keys := []string{}
	var token *string
	for {
		out, err := c.ListObjectsV2(context.Background(), &s3.ListObjectsV2Input{Bucket: &bucket, Prefix: &prefix, ContinuationToken: token})
		if err != nil {
			t.Fatalf("ListObjectsV2: %v", err)
		}
		for _, o := range out.Contents {
			keys = append(keys, *o.Key)
		}
		if !aws.ToBool(out.IsTruncated) {
			return keys
		}
		token = out.NextContinuationToken
	}
}

// ---------------------------------------------------------------------
// credentials API
// ---------------------------------------------------------------------

func TestS3CredentialsApi(t *testing.T) {
	env := newEnv(t, envOptions{s3: true})
	alice, bob := env.newUser("alice"), env.newUser("bob")

	t.Run("requires authentication", func(t *testing.T) {
		for _, route := range []struct{ method, path string }{
			{http.MethodGet, "/api/s3/status"},
			{http.MethodGet, "/api/s3/credentials"},
			{http.MethodPost, "/api/s3/credentials"},
			{http.MethodDelete, "/api/s3/credentials/abc"},
			{http.MethodGet, "/api/s3/root"},
		} {
			res := env.do(route.method, route.path, "", nil)
			expectEqual(t, res.Status, http.StatusUnauthorized, route.method+" "+route.path)
		}
	})

	t.Run("status", func(t *testing.T) {
		res := env.do(http.MethodGet, "/api/s3/status", alice.Token, nil)
		expectStatus(t, res, http.StatusOK)
		expectEqual(t, res.Body["enabled"], any(true), "enabled")
		expectEqual(t, res.str("region"), "us-east-1", "region")
		// the directory and the root key are only for superusers
		expect(t, res.Body["dir"] == nil && res.Body["rootAccessKey"] == nil, "a user must not see the server internals: %s", res)

		su := env.do(http.MethodGet, "/api/s3/status", env.Super.Token, nil)
		expectEqual(t, su.str("dir"), env.S3Dir, "dir")
		expect(t, su.str("rootAccessKey") != "", "root key missing: %s", su)
		expectEqual(t, su.str("metadata"), "xattr", "metadata store")
	})

	t.Run("issue, list and revoke", func(t *testing.T) {
		res := env.do(http.MethodPost, "/api/s3/credentials", alice.Token, map[string]any{"name": "laptop"})
		expectStatus(t, res, http.StatusOK)
		expect(t, strings.HasPrefix(res.str("accessKey"), "BB") && len(res.str("accessKey")) == 20, "unexpected access key %q", res.str("accessKey"))
		expectEqual(t, len(res.str("secretKey")), 40, "secret length")
		expectEqual(t, res.str("role"), "userplus", "role")
		id := res.str("id")

		// the secret is never returned again
		list := env.do(http.MethodGet, "/api/s3/credentials", alice.Token, nil)
		expectStatus(t, list, http.StatusOK)
		expect(t, strings.Contains(string(list.Raw), res.str("accessKey")), "the key must be listed: %s", list)
		expect(t, !strings.Contains(string(list.Raw), res.str("secretKey")), "the secret must never be listed: %s", list)
		expect(t, !strings.Contains(string(list.Raw), `"secret`), "no secret field expected: %s", list)

		// the keys are unique
		other := env.do(http.MethodPost, "/api/s3/credentials", alice.Token, nil)
		expect(t, other.str("accessKey") != res.str("accessKey") && other.str("secretKey") != res.str("secretKey"), "keys must be random")

		// bob can't see, nor delete the keys of alice
		bobList := env.do(http.MethodGet, "/api/s3/credentials", bob.Token, nil)
		expect(t, !strings.Contains(string(bobList.Raw), res.str("accessKey")), "bob must not see alice's keys: %s", bobList)
		expectStatus(t, env.do(http.MethodDelete, "/api/s3/credentials/"+id, bob.Token, nil), http.StatusNotFound)
		// ?all=true is ignored for regular users
		bobAll := env.do(http.MethodGet, "/api/s3/credentials?all=true", bob.Token, nil)
		expect(t, !strings.Contains(string(bobAll.Raw), res.str("accessKey")), "all=true must be ignored for users: %s", bobAll)

		// the superuser sees everything
		all := env.do(http.MethodGet, "/api/s3/credentials?all=true", env.Super.Token, nil)
		expect(t, strings.Contains(string(all.Raw), res.str("accessKey")), "the superuser must see all the keys: %s", all)

		// revoke
		expectStatus(t, env.do(http.MethodDelete, "/api/s3/credentials/"+id, alice.Token, nil), http.StatusNoContent)
		expectStatus(t, env.do(http.MethodDelete, "/api/s3/credentials/"+id, alice.Token, nil), http.StatusNotFound)
	})

	t.Run("roles", func(t *testing.T) {
		// users can't pick a role, superusers can
		expectStatus(t, env.do(http.MethodPost, "/api/s3/credentials", alice.Token, map[string]any{"role": "admin"}), http.StatusForbidden)
		expectStatus(t, env.do(http.MethodPost, "/api/s3/credentials", alice.Token, map[string]any{"role": "userplus"}), http.StatusOK)
		expectStatus(t, env.do(http.MethodPost, "/api/s3/credentials", env.Super.Token, map[string]any{"role": "admin"}), http.StatusOK)
		expectStatus(t, env.do(http.MethodPost, "/api/s3/credentials", env.Super.Token, map[string]any{"role": "superman"}), http.StatusInternalServerError)
		expectStatus(t, env.do(http.MethodPost, "/api/s3/credentials", alice.Token, map[string]any{"name": strings.Repeat("x", 101)}), http.StatusBadRequest)
	})

	t.Run("root credentials", func(t *testing.T) {
		expectStatus(t, env.do(http.MethodGet, "/api/s3/root", alice.Token, nil), http.StatusForbidden)
		root := env.do(http.MethodGet, "/api/s3/root", env.Super.Token, nil)
		expectStatus(t, root, http.StatusOK)
		expect(t, root.str("accessKey") != "" && root.str("secretKey") != "", "root keys missing")

		// the root credential can't be deleted, not even by a superuser
		all := env.do(http.MethodGet, "/api/s3/credentials?all=true", env.Super.Token, nil)
		for _, it := range all.list("items") {
			m := asMap(it)
			if m["accessKey"] == root.str("accessKey") {
				expectStatus(t, env.do(http.MethodDelete, "/api/s3/credentials/"+fmt.Sprint(m["id"]), env.Super.Token, nil), http.StatusBadRequest)
			}
		}
	})

	t.Run("secrets are encrypted at rest", func(t *testing.T) {
		acc := env.issueKey(alice, "enc")
		var stored string
		err := env.app.DB().NewQuery("SELECT [[secret]] FROM {{_s3_accounts}} WHERE [[access]] = {:a}").Bind(map[string]any{"a": acc.Access}).Row(&stored)
		if err != nil {
			t.Fatal(err)
		}
		expect(t, !strings.Contains(stored, acc.Secret), "the secret must not be stored in clear text: %q", stored)
		expect(t, strings.HasPrefix(stored, "enc:") || strings.HasPrefix(stored, "plain:"), "unexpected format %q", stored)
	})
}

// ---------------------------------------------------------------------
// data plane
// ---------------------------------------------------------------------

func TestS3DataPlane(t *testing.T) {
	env := newEnv(t, envOptions{s3: true})
	alice, bob := env.newUser("alice"), env.newUser("bob")
	a, b := env.issueKey(alice, "a"), env.issueKey(bob, "b")
	ctx := context.Background()

	t.Run("bucket lifecycle", func(t *testing.T) {
		mkBucket(t, a.Client, "alice-lifecycle")
		_, err := a.Client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String("alice-lifecycle")})
		expect(t, err == nil, "HeadBucket: %v", err)

		// already exists (owned by me)
		_, err = a.Client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("alice-lifecycle")})
		expectS3Error(t, err, "BucketAlreadyOwnedByYou", "BucketAlreadyExists")

		// invalid names
		for _, name := range []string{"A", "ab", "UPPER-case", "has_underscore", "-leading", "..", ".", "a/b", "../x", strings.Repeat("a", 64), "192.168.0.1"} {
			_, err = a.Client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(name)})
			if err == nil {
				t.Fatalf("bucket name %q should be rejected", name)
			}
		}

		// a non empty bucket can't be deleted
		put(t, a.Client, "alice-lifecycle", "k", []byte("v"))
		_, err = a.Client.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: aws.String("alice-lifecycle")})
		expectS3Error(t, err, "BucketNotEmpty")
		_, err = a.Client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("alice-lifecycle"), Key: aws.String("k")})
		expect(t, err == nil, "DeleteObject: %v", err)
		_, err = a.Client.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: aws.String("alice-lifecycle")})
		expect(t, err == nil, "DeleteBucket: %v", err)
		_, err = a.Client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String("alice-lifecycle")})
		expectS3Error(t, err, "NotFound", "NoSuchBucket")
	})

	t.Run("object CRUD with content integrity", func(t *testing.T) {
		mkBucket(t, a.Client, "alice-crud")
		for _, size := range []int{0, 1, 17, 4096, 1<<20 + 3, 9 << 20} {
			data := randomBytes(size)
			key := fmt.Sprintf("dir/size-%d.bin", size)
			put(t, a.Client, "alice-crud", key, data)
			got := get(t, a.Client, "alice-crud", key)
			expectEqual(t, sum(got), sum(data), fmt.Sprintf("content of %d bytes", size))

			head, err := a.Client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("alice-crud"), Key: &key})
			expect(t, err == nil, "HeadObject: %v", err)
			expectEqual(t, aws.ToInt64(head.ContentLength), int64(size), "content length")
		}

		// the objects are plain files on the filesystem of the server
		onDisk, err := os.ReadFile(filepath.Join(env.S3Dir, "alice-crud", "dir", "size-17.bin"))
		expect(t, err == nil, "the object must exist as a plain file: %v", err)
		expectEqual(t, len(onDisk), 17, "file size on disk")

		// overwrite
		put(t, a.Client, "alice-crud", "over.txt", []byte("first"))
		put(t, a.Client, "alice-crud", "over.txt", []byte("second version"))
		expectEqual(t, string(get(t, a.Client, "alice-crud", "over.txt")), "second version", "overwritten content")

		// delete (idempotent) and missing object
		_, err = a.Client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("alice-crud"), Key: aws.String("over.txt")})
		expect(t, err == nil, "DeleteObject: %v", err)
		_, err = a.Client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("alice-crud"), Key: aws.String("over.txt")})
		expect(t, err == nil, "deleting a missing object must succeed: %v", err)
		_, err = a.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("alice-crud"), Key: aws.String("over.txt")})
		expectS3Error(t, err, "NoSuchKey")
		_, err = a.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("no-such-bucket-x"), Key: aws.String("k")})
		expectS3Error(t, err, "NoSuchBucket")
	})

	t.Run("metadata, content type, range, conditionals", func(t *testing.T) {
		mkBucket(t, a.Client, "alice-meta")
		data := []byte("0123456789abcdefghij")
		_, err := a.Client.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String("alice-meta"), Key: aws.String("m.txt"), Body: bytes.NewReader(data),
			ContentType: aws.String("text/x-custom"), CacheControl: aws.String("max-age=60"),
			ContentDisposition: aws.String(`attachment; filename="m.txt"`),
			Metadata:           map[string]string{"owner": "alice", "note": "plain"},
		})
		expect(t, err == nil, "PutObject: %v", err)

		head, err := a.Client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("alice-meta"), Key: aws.String("m.txt")})
		expect(t, err == nil, "HeadObject: %v", err)
		expectEqual(t, aws.ToString(head.ContentType), "text/x-custom", "content type")
		expectEqual(t, aws.ToString(head.CacheControl), "max-age=60", "cache control")
		expectEqual(t, head.Metadata["owner"], "alice", "user metadata")

		// ranges
		for _, c := range []struct{ rng, want string }{
			{"bytes=0-3", "0123"}, {"bytes=10-", "abcdefghij"}, {"bytes=-5", "fghij"}, {"bytes=5-5", "5"},
		} {
			out, err := a.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("alice-meta"), Key: aws.String("m.txt"), Range: aws.String(c.rng)})
			expect(t, err == nil, "range %s: %v", c.rng, err)
			body, _ := io.ReadAll(out.Body)
			out.Body.Close()
			expectEqual(t, string(body), c.want, "range "+c.rng)
		}
		_, err = a.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("alice-meta"), Key: aws.String("m.txt"), Range: aws.String("bytes=500-600")})
		expectS3Error(t, err, "InvalidRange")

		// conditional requests
		_, err = a.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("alice-meta"), Key: aws.String("m.txt"), IfMatch: aws.String(`"deadbeef"`)})
		expectS3Error(t, err, "PreconditionFailed")
		_, err = a.Client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("alice-meta"), Key: aws.String("m.txt"), Body: strings.NewReader("x"), IfNoneMatch: aws.String("*")})
		expectS3Error(t, err, "PreconditionFailed")
		_, err = a.Client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("alice-meta"), Key: aws.String("fresh.txt"), Body: strings.NewReader("x"), IfNoneMatch: aws.String("*")})
		expect(t, err == nil, "If-None-Match on a new key: %v", err)
	})

	t.Run("awkward object keys", func(t *testing.T) {
		mkBucket(t, a.Client, "alice-keys")
		keys := []string{
			"with space.txt", "unicode/日本語/файл-é.txt", "plus+sign&amp=eq.txt", "percent%20literal.txt", "a/b/c/d/e/f/g.txt",
			"trailing-dot.", "dot.file", ".hidden", "UPPER/Case.TXT", strings.Repeat(strings.Repeat("k", 200)+"/", 4) + "end", "emoji-😀.txt", "semi;colon,comma.txt",
		}
		for i, k := range keys {
			data := []byte(fmt.Sprintf("content-%d", i))
			put(t, a.Client, "alice-keys", k, data)
			expectEqual(t, string(get(t, a.Client, "alice-keys", k)), string(data), "key "+k)
		}
		// a single path segment longer than the 255 bytes of a file name can't be stored by the
		// filesystem backend: it must be refused with a clean S3 error
		_, err := a.Client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("alice-keys"), Key: aws.String(strings.Repeat("k", 300)), Body: strings.NewReader("x")})
		expectS3Error(t, err, "KeyTooLongError")
		put(t, a.Client, "alice-keys", "still-works.txt", []byte("ok"))
		keys = append(keys, "still-works.txt")

		listed := listAll(t, a.Client, "alice-keys", "")
		sort.Strings(listed)
		expectEqual(t, len(listed), len(keys), "listed keys")

		// keys that try to leave the bucket directory never touch the filesystem outside of it
		outside := filepath.Join(filepath.Dir(env.S3Dir), "outside-marker")
		_ = os.Remove(outside)
		for _, k := range []string{"../outside-marker", "a/../../outside-marker", "/etc/passwd-test", "..%2f..%2foutside-marker", "./x/../../y"} {
			_, err := a.Client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("alice-keys"), Key: aws.String(k), Body: strings.NewReader("pwned")})
			_ = err // rejected or stored safely inside the bucket
		}
		_, statErr := os.Stat(outside)
		expect(t, os.IsNotExist(statErr), "an object escaped the bucket directory")
		_, statErr = os.Stat("/etc/passwd-test")
		expect(t, os.IsNotExist(statErr), "an object was written outside of the S3 directory")
	})

	t.Run("listing: prefix, delimiter and pagination", func(t *testing.T) {
		mkBucket(t, a.Client, "alice-list")
		for i := 0; i < 45; i++ {
			put(t, a.Client, "alice-list", fmt.Sprintf("logs/2026/%02d/file%02d.txt", i%3, i), []byte("x"))
		}
		put(t, a.Client, "alice-list", "root.txt", []byte("x"))

		out, err := a.Client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("alice-list"), Delimiter: aws.String("/")})
		expect(t, err == nil, "list: %v", err)
		expectEqual(t, len(out.CommonPrefixes), 1, "common prefixes")
		expectEqual(t, aws.ToString(out.CommonPrefixes[0].Prefix), "logs/", "prefix")
		expectEqual(t, len(out.Contents), 1, "root objects")

		// pagination returns every key once, in order
		var token *string
		seen := []string{}
		pages := 0
		for {
			page, err := a.Client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("alice-list"), Prefix: aws.String("logs/"), MaxKeys: aws.Int32(10), ContinuationToken: token})
			expect(t, err == nil, "page: %v", err)
			pages++
			for _, o := range page.Contents {
				seen = append(seen, *o.Key)
			}
			if !aws.ToBool(page.IsTruncated) {
				break
			}
			token = page.NextContinuationToken
		}
		expectEqual(t, len(seen), 45, "paginated keys")
		expectEqual(t, pages, 5, "pages")
		expect(t, sort.StringsAreSorted(seen), "keys must be sorted")

		// start-after and the v1 API
		sa, err := a.Client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("alice-list"), StartAfter: aws.String("logs/2026/02/zzz")})
		expect(t, err == nil, "start-after: %v", err)
		expectEqual(t, len(sa.Contents), 1, "keys after the marker")
		v1, err := a.Client.ListObjects(ctx, &s3.ListObjectsInput{Bucket: aws.String("alice-list"), Prefix: aws.String("logs/2026/00/")})
		expect(t, err == nil, "ListObjects v1: %v", err)
		expectEqual(t, len(v1.Contents), 15, "v1 keys")
	})

	t.Run("copy, batch delete and tagging", func(t *testing.T) {
		mkBucket(t, a.Client, "alice-copy")
		put(t, a.Client, "alice-copy", "src.txt", []byte("source"))
		_, err := a.Client.CopyObject(ctx, &s3.CopyObjectInput{Bucket: aws.String("alice-copy"), Key: aws.String("dst/copy.txt"), CopySource: aws.String("alice-copy/src.txt")})
		expect(t, err == nil, "CopyObject: %v", err)
		expectEqual(t, string(get(t, a.Client, "alice-copy", "dst/copy.txt")), "source", "copied content")

		// copying from a bucket of another user is denied
		mkBucket(t, b.Client, "bob-copy-src")
		put(t, b.Client, "bob-copy-src", "private.txt", []byte("bob secret"))
		_, err = a.Client.CopyObject(ctx, &s3.CopyObjectInput{Bucket: aws.String("alice-copy"), Key: aws.String("stolen.txt"), CopySource: aws.String("bob-copy-src/private.txt")})
		expectS3Error(t, err, "AccessDenied")

		_, err = a.Client.PutObjectTagging(ctx, &s3.PutObjectTaggingInput{Bucket: aws.String("alice-copy"), Key: aws.String("src.txt"),
			Tagging: &types.Tagging{TagSet: []types.Tag{{Key: aws.String("env"), Value: aws.String("test")}}}})
		expect(t, err == nil, "PutObjectTagging: %v", err)
		tags, err := a.Client.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: aws.String("alice-copy"), Key: aws.String("src.txt")})
		expect(t, err == nil && len(tags.TagSet) == 1, "tags: %v %v", err, tags)

		del, err := a.Client.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String("alice-copy"), Delete: &types.Delete{Objects: []types.ObjectIdentifier{
			{Key: aws.String("src.txt")}, {Key: aws.String("dst/copy.txt")}, {Key: aws.String("missing.txt")},
		}}})
		expect(t, err == nil, "DeleteObjects: %v", err)
		expectEqual(t, len(del.Errors), 0, "batch delete errors")
		expectEqual(t, len(listAll(t, a.Client, "alice-copy", "")), 0, "remaining objects")
	})

	t.Run("multipart upload", func(t *testing.T) {
		mkBucket(t, a.Client, "alice-multipart")
		const part = 5 << 20
		payload := randomBytes(3*part + 12345)

		create, err := a.Client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String("alice-multipart"), Key: aws.String("big.bin"), ContentType: aws.String("application/x-big")})
		expect(t, err == nil, "CreateMultipartUpload: %v", err)

		// another user can't upload parts, list or abort it
		_, err = b.Client.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String("alice-multipart"), Key: aws.String("big.bin"), UploadId: create.UploadId, PartNumber: aws.Int32(1), Body: strings.NewReader("evil")})
		expectS3Error(t, err, "AccessDenied")

		// parts are uploaded concurrently and out of order
		type donePart struct {
			n    int32
			etag string
		}
		results := make(chan donePart, 4)
		var wg sync.WaitGroup
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				start, end := i*part, min((i+1)*part, len(payload))
				out, err := a.Client.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String("alice-multipart"), Key: aws.String("big.bin"), UploadId: create.UploadId, PartNumber: aws.Int32(int32(i + 1)), Body: bytes.NewReader(payload[start:end])})
				if err != nil {
					t.Errorf("UploadPart %d: %v", i+1, err)
					return
				}
				results <- donePart{int32(i + 1), aws.ToString(out.ETag)}
			}(3 - i)
		}
		wg.Wait()
		close(results)
		parts := []types.CompletedPart{}
		for r := range results {
			parts = append(parts, types.CompletedPart{PartNumber: aws.Int32(r.n), ETag: aws.String(r.etag)})
		}
		sort.Slice(parts, func(i, j int) bool { return *parts[i].PartNumber < *parts[j].PartNumber })

		listed, err := a.Client.ListParts(ctx, &s3.ListPartsInput{Bucket: aws.String("alice-multipart"), Key: aws.String("big.bin"), UploadId: create.UploadId})
		expect(t, err == nil && len(listed.Parts) == 4, "ListParts: %v", err)

		_, err = a.Client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String("alice-multipart"), Key: aws.String("big.bin"), UploadId: create.UploadId, MultipartUpload: &types.CompletedMultipartUpload{Parts: parts}})
		expect(t, err == nil, "CompleteMultipartUpload: %v", err)
		expectEqual(t, sum(get(t, a.Client, "alice-multipart", "big.bin")), sum(payload), "multipart content")
		head, _ := a.Client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("alice-multipart"), Key: aws.String("big.bin")})
		expectEqual(t, aws.ToString(head.ContentType), "application/x-big", "content type")

		// abort leaves nothing behind
		abortMe, err := a.Client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String("alice-multipart"), Key: aws.String("aborted.bin")})
		expect(t, err == nil, "CreateMultipartUpload: %v", err)
		_, err = a.Client.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String("alice-multipart"), Key: aws.String("aborted.bin"), UploadId: abortMe.UploadId, PartNumber: aws.Int32(1), Body: bytes.NewReader(randomBytes(part))})
		expect(t, err == nil, "UploadPart: %v", err)
		_, err = a.Client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: aws.String("alice-multipart"), Key: aws.String("aborted.bin"), UploadId: abortMe.UploadId})
		expect(t, err == nil, "AbortMultipartUpload: %v", err)
		_, err = a.Client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("alice-multipart"), Key: aws.String("aborted.bin")})
		expectS3Error(t, err, "NotFound", "NoSuchKey")
		uploads, err := a.Client.ListMultipartUploads(ctx, &s3.ListMultipartUploadsInput{Bucket: aws.String("alice-multipart")})
		expect(t, err == nil && len(uploads.Uploads) == 0, "no pending upload expected: %v %v", err, uploads)

		// wrong ETag / too small parts are refused
		small, _ := a.Client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String("alice-multipart"), Key: aws.String("small.bin")})
		p1, _ := a.Client.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String("alice-multipart"), Key: aws.String("small.bin"), UploadId: small.UploadId, PartNumber: aws.Int32(1), Body: strings.NewReader("tiny")})
		p2, _ := a.Client.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String("alice-multipart"), Key: aws.String("small.bin"), UploadId: small.UploadId, PartNumber: aws.Int32(2), Body: strings.NewReader("tiny")})
		_, err = a.Client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String("alice-multipart"), Key: aws.String("small.bin"), UploadId: small.UploadId, MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{
			{PartNumber: aws.Int32(1), ETag: p1.ETag}, {PartNumber: aws.Int32(2), ETag: p2.ETag}}}})
		expectS3Error(t, err, "EntityTooSmall")
		_, err = a.Client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String("alice-multipart"), Key: aws.String("small.bin"), UploadId: small.UploadId, MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{
			{PartNumber: aws.Int32(1), ETag: aws.String(`"00000000000000000000000000000000"`)}}}})
		expectS3Error(t, err, "InvalidPart")
	})

	t.Run("presigned URLs", func(t *testing.T) {
		mkBucket(t, a.Client, "alice-presign")
		presigner := s3.NewPresignClient(a.Client)

		putURL, err := presigner.PresignPutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("alice-presign"), Key: aws.String("up.txt")}, s3.WithPresignExpires(time.Minute))
		expect(t, err == nil, "presign put: %v", err)
		req, _ := http.NewRequest(http.MethodPut, putURL.URL, strings.NewReader("uploaded by url"))
		res, err := http.DefaultClient.Do(req)
		expect(t, err == nil && res.StatusCode == http.StatusOK, "presigned PUT: %v %v", err, res)
		res.Body.Close()

		getURL, err := presigner.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("alice-presign"), Key: aws.String("up.txt")}, s3.WithPresignExpires(time.Minute))
		expect(t, err == nil, "presign get: %v", err)
		res, err = http.Get(getURL.URL)
		expect(t, err == nil && res.StatusCode == http.StatusOK, "presigned GET: %v %v", err, res)
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		expectEqual(t, string(body), "uploaded by url", "presigned content")

		// tampering with the URL (another key) invalidates the signature
		tampered := strings.Replace(getURL.URL, "up.txt", "other.txt", 1)
		res, _ = http.Get(tampered)
		expectEqual(t, res.StatusCode, http.StatusForbidden, "tampered presigned URL")
		res.Body.Close()

		// an expired URL is refused
		expired, err := presigner.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("alice-presign"), Key: aws.String("up.txt")}, s3.WithPresignExpires(time.Second))
		expect(t, err == nil, "presign: %v", err)
		time.Sleep(2500 * time.Millisecond)
		res, _ = http.Get(expired.URL)
		expectEqual(t, res.StatusCode, http.StatusForbidden, "expired presigned URL")
		res.Body.Close()

		// a presigned URL of bob can't read a bucket of alice
		bobURL, err := s3.NewPresignClient(b.Client).PresignGetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("alice-presign"), Key: aws.String("up.txt")}, s3.WithPresignExpires(time.Minute))
		expect(t, err == nil, "presign: %v", err)
		res, _ = http.Get(bobURL.URL)
		expectEqual(t, res.StatusCode, http.StatusForbidden, "bob's presigned URL on alice's bucket")
		res.Body.Close()
	})

	t.Run("anonymous and badly signed requests are refused", func(t *testing.T) {
		mkBucket(t, a.Client, "alice-anon")
		put(t, a.Client, "alice-anon", "private.txt", []byte("private"))

		for _, path := range []string{"/", "/alice-anon", "/alice-anon/private.txt"} {
			res, err := http.Get("http://" + env.S3Addr + path)
			expect(t, err == nil, "request: %v", err)
			expectEqual(t, res.StatusCode, http.StatusForbidden, "anonymous GET "+path)
			res.Body.Close()
		}
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			req, _ := http.NewRequest(method, "http://"+env.S3Addr+"/alice-anon/private.txt", strings.NewReader("x"))
			res, err := http.DefaultClient.Do(req)
			expect(t, err == nil, "request: %v", err)
			expectEqual(t, res.StatusCode, http.StatusForbidden, "anonymous "+method)
			res.Body.Close()
		}
		expectEqual(t, string(get(t, a.Client, "alice-anon", "private.txt")), "private", "the object must be untouched")

		// wrong secret and unknown access key
		_, err := env.s3Client(a.Access, "wrong-secret-wrong-secret-wrong-secret-1234").ListBuckets(ctx, &s3.ListBucketsInput{})
		expectS3Error(t, err, "SignatureDoesNotMatch")
		_, err = env.s3Client("BBDOESNOTEXIST00000000", a.Secret).ListBuckets(ctx, &s3.ListBucketsInput{})
		expectS3Error(t, err, "InvalidAccessKeyId")
		// the secret of one key never works with the access key of another
		_, err = env.s3Client(a.Access, b.Secret).ListBuckets(ctx, &s3.ListBucketsInput{})
		expectS3Error(t, err, "SignatureDoesNotMatch")
	})

	t.Run("users are isolated from each other", func(t *testing.T) {
		mkBucket(t, a.Client, "alice-private")
		put(t, a.Client, "alice-private", "diary.txt", []byte("dear diary"))
		mkBucket(t, b.Client, "bob-private")
		put(t, b.Client, "bob-private", "notes.txt", []byte("bob notes"))

		// bob can't read, list, write, delete nor inspect alice's bucket
		_, err := b.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("alice-private"), Key: aws.String("diary.txt")})
		expectS3Error(t, err, "AccessDenied")
		_, err = b.Client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("alice-private"), Key: aws.String("diary.txt")})
		expect(t, err != nil, "HeadObject must be denied")
		_, err = b.Client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("alice-private")})
		expectS3Error(t, err, "AccessDenied")
		_, err = b.Client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("alice-private"), Key: aws.String("evil.txt"), Body: strings.NewReader("x")})
		expectS3Error(t, err, "AccessDenied")
		_, err = b.Client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("alice-private"), Key: aws.String("diary.txt")})
		expectS3Error(t, err, "AccessDenied")
		_, err = b.Client.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: aws.String("alice-private")})
		expectS3Error(t, err, "AccessDenied")
		_, err = b.Client.PutBucketAcl(ctx, &s3.PutBucketAclInput{Bucket: aws.String("alice-private"), ACL: types.BucketCannedACLPublicRead})
		expectS3Error(t, err, "AccessDenied")
		_, err = b.Client.GetBucketAcl(ctx, &s3.GetBucketAclInput{Bucket: aws.String("alice-private")})
		expectS3Error(t, err, "AccessDenied")
		_, err = b.Client.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{Bucket: aws.String("alice-private"), Policy: aws.String(`{"Version":"2012-10-17","Statement":[]}`)})
		expect(t, err != nil, "PutBucketPolicy on another user's bucket must be denied")
		delOut, err := b.Client.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String("alice-private"), Delete: &types.Delete{Objects: []types.ObjectIdentifier{{Key: aws.String("diary.txt")}}}})
		expect(t, err != nil || (delOut != nil && len(delOut.Errors) > 0), "batch delete on another user's bucket must be denied: %v %v", err, delOut)
		expectEqual(t, string(get(t, a.Client, "alice-private", "diary.txt")), "dear diary", "alice's object must be intact")

		// a bucket name taken by someone else can't be created, nor hijacked
		_, err = b.Client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("alice-private")})
		expectS3Error(t, err, "BucketAlreadyExists")

		// every user only lists its own buckets
		names := func(c *s3.Client) []string {
			out, err := c.ListBuckets(ctx, &s3.ListBucketsInput{})
			expect(t, err == nil, "ListBuckets: %v", err)
			res := []string{}
			for _, bk := range out.Buckets {
				res = append(res, *bk.Name)
			}
			return res
		}
		for _, n := range names(b.Client) {
			expect(t, !strings.HasPrefix(n, "alice-"), "bob must not list %q", n)
		}
		expect(t, contains(names(a.Client), "alice-private") && !contains(names(a.Client), "bob-private"), "alice's buckets: %v", names(a.Client))

		// two keys of the same user share the buckets of the user
		a2 := env.issueKey(alice, "second-key")
		expectEqual(t, string(get(t, a2.Client, "alice-private", "diary.txt")), "dear diary", "a second key of the same user")
		put(t, a2.Client, "alice-private", "from-key-2.txt", []byte("2"))
		expectEqual(t, string(get(t, a.Client, "alice-private", "from-key-2.txt")), "2", "an object written with another key of the same user")
		mkBucket(t, a2.Client, "alice-made-by-key-2")
		_, err = a.Client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String("alice-made-by-key-2")})
		expect(t, err == nil, "a bucket made with key 2 must be reachable with key 1: %v", err)
		_, err = b.Client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String("alice-made-by-key-2")})
		expect(t, err != nil, "bob must not reach it")
	})

	t.Run("rotating a key keeps the buckets", func(t *testing.T) {
		old := env.issueKey(alice, "old-key")
		mkBucket(t, old.Client, "alice-rotation")
		put(t, old.Client, "alice-rotation", "data.txt", []byte("survives"))

		fresh := env.issueKey(alice, "new-key")
		expectStatus(t, env.do(http.MethodDelete, "/api/s3/credentials/"+old.Id, alice.Token, nil), http.StatusNoContent)

		_, err := old.Client.ListBuckets(ctx, &s3.ListBucketsInput{})
		expectS3Error(t, err, "InvalidAccessKeyId")
		expectEqual(t, string(get(t, fresh.Client, "alice-rotation", "data.txt")), "survives", "data after the rotation")
		put(t, fresh.Client, "alice-rotation", "more.txt", []byte("writable"))
		_, err = b.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("alice-rotation"), Key: aws.String("data.txt")})
		expectS3Error(t, err, "AccessDenied")
	})

	t.Run("the root account and the default bucket", func(t *testing.T) {
		root := env.rootClient()
		out, err := root.ListBuckets(ctx, &s3.ListBucketsInput{})
		expect(t, err == nil, "root ListBuckets: %v", err)
		names := []string{}
		for _, bk := range out.Buckets {
			names = append(names, *bk.Name)
		}
		// the root sees every bucket, including the default bucket of the storage provider
		for _, want := range []string{"bosbase", "alice-private", "bob-private"} {
			expect(t, contains(names, want), "root must list %q: %v", want, names)
		}
		expectEqual(t, string(get(t, root, "bob-private", "notes.txt")), "bob notes", "root reads any bucket")

		// the default bucket is not accessible with the keys of the users
		_, err = a.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("bosbase"), Key: aws.String("anything")})
		expectS3Error(t, err, "AccessDenied")
		_, err = a.Client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("bosbase"), Key: aws.String("evil"), Body: strings.NewReader("x")})
		expectS3Error(t, err, "AccessDenied")
		_, err = a.Client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("bosbase")})
		expectS3Error(t, err, "AccessDenied")
	})

	t.Run("a superuser admin key can manage all the buckets", func(t *testing.T) {
		res := env.do(http.MethodPost, "/api/s3/credentials", env.Super.Token, map[string]any{"role": "admin", "name": "ops"})
		expectStatus(t, res, http.StatusOK)
		admin := env.s3Client(res.str("accessKey"), res.str("secretKey"))
		expectEqual(t, string(get(t, admin, "alice-private", "diary.txt")), "dear diary", "admin reads alice's object")
		_, err := admin.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("alice-private"), Key: aws.String("diary.txt")})
		expect(t, err == nil, "admin deletes alice's object: %v", err)
		_, err = a.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("alice-private"), Key: aws.String("diary.txt")})
		expectS3Error(t, err, "NoSuchKey")
	})

	t.Run("revoked keys stop working immediately", func(t *testing.T) {
		k := env.issueKey(alice, "to-revoke")
		mkBucket(t, k.Client, "alice-revoke")
		expectStatus(t, env.do(http.MethodDelete, "/api/s3/credentials/"+k.Id, alice.Token, nil), http.StatusNoContent)
		_, err := k.Client.ListBuckets(ctx, &s3.ListBucketsInput{})
		expectS3Error(t, err, "InvalidAccessKeyId")
		// the data and the other keys of the user are untouched
		_, err = a.Client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String("alice-revoke")})
		expect(t, err == nil, "the bucket must still be reachable with another key: %v", err)
	})

	t.Run("deleting a BosBase user revokes the keys", func(t *testing.T) {
		carol := env.newUser("carol")
		k := env.issueKey(carol, "carol-key")
		mkBucket(t, k.Client, "carol-bucket")
		rec, err := env.app.FindRecordById("users", carol.Id)
		if err != nil {
			t.Fatal(err)
		}
		if err := env.app.Delete(rec); err != nil {
			t.Fatal(err)
		}
		_, err = k.Client.ListBuckets(ctx, &s3.ListBucketsInput{})
		expectS3Error(t, err, "InvalidAccessKeyId")
		var n int
		_ = env.app.DB().NewQuery("SELECT COUNT(*) FROM {{_s3_accounts}} WHERE [[owner]] = {:o}").Bind(map[string]any{"o": carol.Id}).Row(&n)
		expectEqual(t, n, 0, "remaining keys of the deleted user")
	})

	t.Run("the working directory of the process is untouched", func(t *testing.T) {
		wd, _ := os.Getwd()
		expect(t, !strings.HasPrefix(wd, env.S3Dir), "the S3 backend must not chdir (cwd=%s)", wd)
	})
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------
// durability: restart, hot key changes
// ---------------------------------------------------------------------

func TestS3SurvivesRestart(t *testing.T) {
	env := newEnv(t, envOptions{s3: true})
	alice, bob := env.newUser("alice"), env.newUser("bob")
	a, b := env.issueKey(alice, "a"), env.issueKey(bob, "b")
	ctx := context.Background()

	mkBucket(t, a.Client, "persist-bucket")
	data := randomBytes(3 << 20)
	_, err := a.Client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("persist-bucket"), Key: aws.String("data/blob.bin"), Body: bytes.NewReader(data),
		ContentType: aws.String("application/x-persist"), Metadata: map[string]string{"k": "v"}})
	expect(t, err == nil, "PutObject: %v", err)
	rootBefore := env.do(http.MethodGet, "/api/s3/root", env.Super.Token, nil)

	// an upload that is still in progress while the server restarts
	pending, err := a.Client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String("persist-bucket"), Key: aws.String("pending.bin")})
	expect(t, err == nil, "CreateMultipartUpload: %v", err)
	part, err := a.Client.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String("persist-bucket"), Key: aws.String("pending.bin"), UploadId: pending.UploadId, PartNumber: aws.Int32(1), Body: bytes.NewReader(randomBytes(5 << 20))})
	expect(t, err == nil, "UploadPart: %v", err)

	env.restartS3()

	// same credentials, same data, same ACLs, same metadata
	got := get(t, a.Client, "persist-bucket", "data/blob.bin")
	expectEqual(t, sum(got), sum(data), "content after the restart")
	head, err := a.Client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("persist-bucket"), Key: aws.String("data/blob.bin")})
	expect(t, err == nil, "HeadObject: %v", err)
	expectEqual(t, aws.ToString(head.ContentType), "application/x-persist", "content type after the restart")
	expectEqual(t, head.Metadata["k"], "v", "metadata after the restart")

	_, err = b.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("persist-bucket"), Key: aws.String("data/blob.bin")})
	expectS3Error(t, err, "AccessDenied")

	rootAfter := env.do(http.MethodGet, "/api/s3/root", env.Super.Token, nil)
	expectEqual(t, rootAfter.str("accessKey"), rootBefore.str("accessKey"), "root access key after the restart")
	expectEqual(t, rootAfter.str("secretKey"), rootBefore.str("secretKey"), "root secret key after the restart")

	// the interrupted multipart upload can be completed
	_, err = a.Client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String("persist-bucket"), Key: aws.String("pending.bin"), UploadId: pending.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{{PartNumber: aws.Int32(1), ETag: part.ETag}}}})
	expect(t, err == nil, "CompleteMultipartUpload after the restart: %v", err)

	// new keys work right after the restart and old data is still writable
	c := env.issueKey(alice, "after-restart")
	put(t, c.Client, "persist-bucket", "after.txt", []byte("written after the restart"))
	expectEqual(t, string(get(t, a.Client, "persist-bucket", "after.txt")), "written after the restart", "content written after the restart")

	// the built-in storage provider is not duplicated by the restart
	var n int
	_ = env.app.DB().NewQuery("SELECT COUNT(*) FROM {{_storage_providers}} WHERE [[name]] = 'bosbase-s3'").Row(&n)
	expectEqual(t, n, 1, "built-in providers after the restart")
}

// ---------------------------------------------------------------------
// concurrency and load
// ---------------------------------------------------------------------

func TestS3Concurrency(t *testing.T) {
	env := newEnv(t, envOptions{s3: true})
	alice, bob := env.newUser("alice"), env.newUser("bob")
	a, b := env.issueKey(alice, "a"), env.issueKey(bob, "b")
	ctx := context.Background()

	workers, perWorker := 48, 20
	if testing.Short() {
		workers, perWorker = 8, 5
	}

	t.Run("many users writing and reading in parallel keep their data", func(t *testing.T) {
		mkBucket(t, a.Client, "alice-load")
		mkBucket(t, b.Client, "bob-load")

		var failures atomic.Int32
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				c, bucket := a.Client, "alice-load"
				if w%2 == 1 {
					c, bucket = b.Client, "bob-load"
				}
				for i := 0; i < perWorker; i++ {
					data := randomBytes(1 + (w*7919+i*104729)%(256<<10))
					key := fmt.Sprintf("w%02d/obj%03d.bin", w, i)
					if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &key, Body: bytes.NewReader(data)}); err != nil {
						t.Errorf("put %s: %v", key, err)
						failures.Add(1)
						return
					}
					out, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &key})
					if err != nil {
						t.Errorf("get %s: %v", key, err)
						failures.Add(1)
						return
					}
					body, _ := io.ReadAll(out.Body)
					out.Body.Close()
					if sum(body) != sum(data) {
						t.Errorf("corrupted object %s", key)
						failures.Add(1)
						return
					}
				}
			}(w)
		}
		wg.Wait()
		expectEqual(t, failures.Load(), int32(0), "failures")

		expectEqual(t, len(listAll(t, a.Client, "alice-load", "")), workers/2*perWorker, "alice's objects")
		expectEqual(t, len(listAll(t, b.Client, "bob-load", "")), workers/2*perWorker, "bob's objects")
	})

	t.Run("concurrent overwrites of the same key never produce a mixed object", func(t *testing.T) {
		mkBucket(t, a.Client, "alice-race")
		const writers = 16
		payloads := make([][]byte, writers)
		valid := map[string]int{}
		for i := range payloads {
			payloads[i] = bytes.Repeat([]byte{byte('A' + i)}, 512<<10)
			valid[sum(payloads[i])] = i
		}
		var wg sync.WaitGroup
		stop := make(chan struct{})
		var readErrs atomic.Int32

		// readers must always see one complete version
		for r := 0; r < 4; r++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
					}
					out, err := a.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("alice-race"), Key: aws.String("hot.bin")})
					if err != nil {
						if s3Code(err) == "NoSuchKey" {
							continue
						}
						readErrs.Add(1)
						t.Errorf("read: %v", err)
						return
					}
					body, _ := io.ReadAll(out.Body)
					out.Body.Close()
					if _, ok := valid[sum(body)]; !ok {
						readErrs.Add(1)
						t.Errorf("a reader saw a corrupted/mixed object (%d bytes)", len(body))
						return
					}
				}
			}()
		}

		var writeWg sync.WaitGroup
		for i := 0; i < writers; i++ {
			writeWg.Add(1)
			go func(i int) {
				defer writeWg.Done()
				for round := 0; round < 5; round++ {
					put(t, a.Client, "alice-race", "hot.bin", payloads[i])
				}
			}(i)
		}
		writeWg.Wait()
		close(stop)
		wg.Wait()
		expectEqual(t, readErrs.Load(), int32(0), "reader errors")
		_, ok := valid[sum(get(t, a.Client, "alice-race", "hot.bin"))]
		expect(t, ok, "the final object must be one of the written versions")
	})

	t.Run("concurrent creation of the same bucket has a single owner", func(t *testing.T) {
		var wg sync.WaitGroup
		var okA, okB atomic.Int32
		for i := 0; i < 10; i++ {
			wg.Add(2)
			go func() {
				defer wg.Done()
				if _, err := a.Client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("contended-bucket")}); err == nil {
					okA.Add(1)
				}
			}()
			go func() {
				defer wg.Done()
				if _, err := b.Client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("contended-bucket")}); err == nil {
					okB.Add(1)
				}
			}()
		}
		wg.Wait()
		// exactly one user owns the bucket and the other one is locked out
		expect(t, (okA.Load() > 0) != (okB.Load() > 0), "both users created the bucket (a=%d b=%d)", okA.Load(), okB.Load())
		winner, loser := a.Client, b.Client
		if okB.Load() > 0 {
			winner, loser = b.Client, a.Client
		}
		put(t, winner, "contended-bucket", "mine.txt", []byte("owner"))
		_, err := loser.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("contended-bucket"), Key: aws.String("mine.txt")})
		expectS3Error(t, err, "AccessDenied")
	})

	t.Run("a large listing stays consistent", func(t *testing.T) {
		n := 3000
		if testing.Short() {
			n = 300
		}
		mkBucket(t, a.Client, "alice-many")
		var wg sync.WaitGroup
		jobs := make(chan int, n)
		for w := 0; w < 32; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range jobs {
					put(t, a.Client, "alice-many", fmt.Sprintf("k/%05d", i), []byte("x"))
				}
			}()
		}
		for i := 0; i < n; i++ {
			jobs <- i
		}
		close(jobs)
		wg.Wait()
		keys := listAll(t, a.Client, "alice-many", "k/")
		expectEqual(t, len(keys), n, "listed keys")
		expect(t, sort.StringsAreSorted(keys), "keys must be listed in order")
		seen := map[string]bool{}
		for _, k := range keys {
			expect(t, !seen[k], "duplicate key %s", k)
			seen[k] = true
		}
	})

	t.Run("a client that aborts an upload leaves no partial object", func(t *testing.T) {
		mkBucket(t, a.Client, "alice-abort")
		for i := 0; i < 5; i++ {
			cctx, cancel := context.WithCancel(ctx)
			pr, pw := io.Pipe()
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = a.Client.PutObject(cctx, &s3.PutObjectInput{Bucket: aws.String("alice-abort"), Key: aws.String("partial.bin"), Body: pr, ContentLength: aws.Int64(64 << 20)})
			}()
			_, _ = pw.Write(randomBytes(1 << 20))
			cancel()
			_ = pw.CloseWithError(errors.New("client went away"))
			<-done
		}
		time.Sleep(300 * time.Millisecond)
		_, err := a.Client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("alice-abort"), Key: aws.String("partial.bin")})
		expectS3Error(t, err, "NotFound", "NoSuchKey")
		// and the server is still healthy
		put(t, a.Client, "alice-abort", "ok.txt", []byte("still alive"))
		leftovers := 0
		_ = filepath.Walk(filepath.Join(env.S3Dir, "alice-abort"), func(p string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() && strings.Contains(p, "partial") {
				leftovers++
			}
			return nil
		})
		expectEqual(t, leftovers, 0, "partial files left on the disk")
	})
}

// TestS3LargeObject uploads and downloads a multi hundred MB object with a bounded memory use.
func TestS3LargeObject(t *testing.T) {
	if testing.Short() {
		t.Skip("skipped in short mode")
	}
	env := newEnv(t, envOptions{s3: true})
	alice := env.newUser("alice")
	a := env.issueKey(alice, "a")
	ctx := context.Background()
	mkBucket(t, a.Client, "alice-large")

	const partSize = 16 << 20
	const parts = 24 // 384 MiB
	create, err := a.Client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String("alice-large"), Key: aws.String("huge.bin")})
	expect(t, err == nil, "CreateMultipartUpload: %v", err)

	h := sha256.New()
	completed := make([]types.CompletedPart, parts)
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	chunks := make([][]byte, parts)
	for i := range chunks {
		chunks[i] = randomBytes(partSize)
		h.Write(chunks[i])
	}
	for i := 0; i < parts; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			out, err := a.Client.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String("alice-large"), Key: aws.String("huge.bin"), UploadId: create.UploadId, PartNumber: aws.Int32(int32(i + 1)), Body: bytes.NewReader(chunks[i])})
			if err != nil {
				t.Errorf("part %d: %v", i+1, err)
				return
			}
			completed[i] = types.CompletedPart{PartNumber: aws.Int32(int32(i + 1)), ETag: out.ETag}
		}(i)
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	_, err = a.Client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String("alice-large"), Key: aws.String("huge.bin"), UploadId: create.UploadId, MultipartUpload: &types.CompletedMultipartUpload{Parts: completed}})
	expect(t, err == nil, "CompleteMultipartUpload: %v", err)
	chunks = nil
	want := hex.EncodeToString(h.Sum(nil))

	out, err := a.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("alice-large"), Key: aws.String("huge.bin")})
	expect(t, err == nil, "GetObject: %v", err)
	defer out.Body.Close()
	expectEqual(t, aws.ToInt64(out.ContentLength), int64(partSize*parts), "size")
	dl := sha256.New()
	n, err := io.Copy(dl, out.Body)
	expect(t, err == nil, "download: %v", err)
	expectEqual(t, n, int64(partSize*parts), "downloaded bytes")
	expectEqual(t, hex.EncodeToString(dl.Sum(nil)), want, "sha256 of the 384MiB object")

	// ranged read in the middle
	rng, err := a.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("alice-large"), Key: aws.String("huge.bin"), Range: aws.String(fmt.Sprintf("bytes=%d-%d", 100<<20, 100<<20+1023))})
	expect(t, err == nil, "ranged GetObject: %v", err)
	body, _ := io.ReadAll(rng.Body)
	rng.Body.Close()
	expectEqual(t, len(body), 1024, "range length")
}

// TestS3RegisterFollowsTheApp checks the way the serve command wires the server:
// it starts when the app serves and stops when the app terminates.
func TestS3RegisterFollowsTheApp(t *testing.T) {
	env := newEnv(t, envOptions{s3: true, register: true})
	alice := env.newUser("alice")
	a := env.issueKey(alice, "a")
	mkBucket(t, a.Client, "register-bucket")
	put(t, a.Client, "register-bucket", "k", []byte("v"))

	env.cleanupApp() // triggers OnTerminate

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := http.Get("http://" + env.S3Addr + "/_s3_health"); err != nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	_, err := http.Get("http://" + env.S3Addr + "/_s3_health")
	expect(t, err != nil, "the S3 server must stop with the app")
}
