package integration

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// anonStatus sends an unsigned request and returns the status and body.
func anonStatus(t *testing.T, method, url, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// TestS3AnonymousAccess checks that the built-in S3 server can only be used with the key of a BosBase user,
// even when a user tries to make a bucket public with an ACL or a bucket policy.
func TestS3AnonymousAccess(t *testing.T) {
	env := newEnv(t, envOptions{s3: true})
	alice := env.newUser("alice")
	a := env.issueKey(alice, "a")
	ctx := context.Background()
	base := "http://" + env.S3Addr

	mkBucket(t, a.Client, "anon-bucket")
	put(t, a.Client, "anon-bucket", "secret.txt", []byte("top secret"))

	mustBeDenied := func(t *testing.T, what string) {
		t.Helper()
		for _, p := range []string{"/", "/anon-bucket", "/anon-bucket?list-type=2", "/anon-bucket/secret.txt", "/anon-bucket?acl", "/anon-bucket?policy"} {
			code, body := anonStatus(t, http.MethodGet, base+p, "")
			if code == http.StatusOK || strings.Contains(body, "top secret") {
				t.Fatalf("%s: anonymous GET %s answered %d %s", what, p, code, body)
			}
		}
		for _, m := range []string{http.MethodPut, http.MethodDelete, http.MethodPost} {
			code, _ := anonStatus(t, m, base+"/anon-bucket/new.txt", "x")
			if code < 400 {
				t.Fatalf("%s: anonymous %s answered %d", what, m, code)
			}
		}
		code, _ := anonStatus(t, http.MethodPut, base+"/anon-created-bucket", "")
		if code < 400 {
			t.Fatalf("%s: anonymous bucket creation answered %d", what, code)
		}
		if got := string(get(t, a.Client, "anon-bucket", "secret.txt")); got != "top secret" {
			t.Fatalf("%s: object changed: %q", what, got)
		}
	}

	t.Run("private by default", func(t *testing.T) { mustBeDenied(t, "default") })

	t.Run("a public-read ACL does not open the bucket", func(t *testing.T) {
		for _, acl := range []types.BucketCannedACL{types.BucketCannedACLPublicRead, types.BucketCannedACLPublicReadWrite} {
			_, err := a.Client.PutBucketAcl(ctx, &s3.PutBucketAclInput{Bucket: aws.String("anon-bucket"), ACL: acl})
			t.Logf("PutBucketAcl %s: %v", acl, err)
			mustBeDenied(t, "ACL "+string(acl))
		}
		_, err := a.Client.PutObjectAcl(ctx, &s3.PutObjectAclInput{Bucket: aws.String("anon-bucket"), Key: aws.String("secret.txt"), ACL: types.ObjectCannedACLPublicRead})
		t.Logf("PutObjectAcl public-read: %v", err)
		mustBeDenied(t, "object ACL")
	})

	t.Run("a bucket policy for everybody does not open the bucket", func(t *testing.T) {
		for _, action := range []string{"s3:GetObject", "s3:*"} {
			policy := fmt.Sprintf(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":"%s","Resource":["arn:aws:s3:::anon-bucket","arn:aws:s3:::anon-bucket/*"]}]}`, action)
			_, err := a.Client.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{Bucket: aws.String("anon-bucket"), Policy: aws.String(policy)})
			expectS3Error(t, err, "MalformedPolicy")
			mustBeDenied(t, "policy "+action)
		}
		for _, principal := range []string{`{"AWS":"*"}`, `{"AWS":["*"]}`, `["*"]`} {
			policy := fmt.Sprintf(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":%s,"Action":"s3:GetObject","Resource":"arn:aws:s3:::anon-bucket/*"}]}`, principal)
			_, err := a.Client.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{Bucket: aws.String("anon-bucket"), Policy: aws.String(policy)})
			expectS3Error(t, err, "MalformedPolicy")
		}
		policy := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","NotPrincipal":{"AWS":"x"},"Action":"s3:GetObject","Resource":"arn:aws:s3:::anon-bucket/*"}]}`
		_, err := a.Client.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{Bucket: aws.String("anon-bucket"), Policy: aws.String(policy)})
		expectS3Error(t, err, "MalformedPolicy")
		_, err = a.Client.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{Bucket: aws.String("anon-bucket"), Policy: aws.String("not json")})
		expectS3Error(t, err, "MalformedPolicy")
		mustBeDenied(t, "malformed policies")
	})

	t.Run("another user cannot grant themselves access with ACL or policy", func(t *testing.T) {
		bob := env.newUser("bob")
		b := env.issueKey(bob, "b")
		_, err := b.Client.PutBucketAcl(ctx, &s3.PutBucketAclInput{Bucket: aws.String("anon-bucket"), ACL: types.BucketCannedACLPublicReadWrite})
		expect(t, err != nil, "bob changed the ACL of alice's bucket")
		policy := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":"s3:*","Resource":["arn:aws:s3:::anon-bucket","arn:aws:s3:::anon-bucket/*"]}]}`
		_, err = b.Client.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{Bucket: aws.String("anon-bucket"), Policy: aws.String(policy)})
		expect(t, err != nil, "bob set a policy on alice's bucket")
		_, err = b.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("anon-bucket"), Key: aws.String("secret.txt")})
		expect(t, err != nil, "bob read alice's object")
		mustBeDenied(t, "bob attempts")
	})

	t.Run("tampered, truncated and expired signatures", func(t *testing.T) {
		ps := s3.NewPresignClient(a.Client)
		req, err := ps.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("anon-bucket"), Key: aws.String("secret.txt")}, func(o *s3.PresignOptions) { o.Expires = 2 * time.Second })
		expect(t, err == nil, "presign: %v", err)
		code, body := anonStatus(t, http.MethodGet, req.URL, "")
		expectEqual(t, code, http.StatusOK, "valid presigned URL")
		expectEqual(t, body, "top secret", "presigned body")

		// another object with the same signature
		other := strings.Replace(req.URL, "secret.txt", "other.txt", 1)
		code, _ = anonStatus(t, http.MethodGet, other, "")
		expect(t, code >= 400, "signature reused on another key: %d", code)
		// a changed signature
		i := strings.Index(req.URL, "X-Amz-Signature=")
		bad := req.URL[:i+16] + strings.Repeat("0", 64)
		code, _ = anonStatus(t, http.MethodGet, bad, "")
		expect(t, code >= 400, "forged signature: %d", code)
		// a truncated signature
		code, _ = anonStatus(t, http.MethodGet, req.URL[:len(req.URL)-10], "")
		expect(t, code >= 400, "truncated signature: %d", code)
		// the same URL used for another method
		code, _ = anonStatus(t, http.MethodDelete, req.URL, "")
		expect(t, code >= 400, "GET signature used for DELETE: %d", code)
		expectEqual(t, string(get(t, a.Client, "anon-bucket", "secret.txt")), "top secret", "object after the forged requests")

		time.Sleep(3 * time.Second)
		code, _ = anonStatus(t, http.MethodGet, req.URL, "")
		expect(t, code >= 400, "expired presigned URL answered %d", code)
	})

	t.Run("garbage authorization headers", func(t *testing.T) {
		for _, h := range []string{"", "Bearer abc", "AWS4-HMAC-SHA256", "AWS4-HMAC-SHA256 Credential=/x", "AWS4-HMAC-SHA256 Credential=" + a.Access + "/20200101/us-east-1/s3/aws4_request, SignedHeaders=host, Signature=00"} {
			req, _ := http.NewRequest(http.MethodGet, base+"/anon-bucket/secret.txt", nil)
			req.Header.Set("Authorization", h)
			res, err := http.DefaultClient.Do(req)
			expect(t, err == nil, "request: %v", err)
			b, _ := io.ReadAll(res.Body)
			res.Body.Close()
			expect(t, res.StatusCode >= 400 && !strings.Contains(string(b), "top secret"), "header %q answered %d", h, res.StatusCode)
		}
	})

	t.Run("a key that is not issued by BosBase is refused", func(t *testing.T) {
		_, err := env.s3Client("AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY").ListBuckets(ctx, &s3.ListBucketsInput{})
		expectS3Error(t, err, "InvalidAccessKeyId")
		// the principal id used internally is not a login key
		_, err = env.s3Client("bb-"+alice.Id, a.Secret).ListBuckets(ctx, &s3.ListBucketsInput{})
		expect(t, err != nil, "the internal principal id worked as an access key")
	})
}
