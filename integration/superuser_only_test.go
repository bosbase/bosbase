package integration

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func TestSuperuserOnly(t *testing.T) {
	t.Setenv("PB_SUPERUSER_ONLY", "")
	env := newEnv(t, envOptions{s3: true})
	// the password logins below must not require a second factor
	users, err := env.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	users.MFA.Enabled = false
	if err := env.app.Save(users); err != nil {
		t.Fatal(err)
	}
	user := env.newUser("regular")
	key := env.issueKey(user, "regular")
	admin := env.issueKey(env.Super, "admin")
	const bucket = "mode-check"
	mkBucket(t, key.Client, bucket)
	put(t, key.Client, bucket, "test.txt", []byte("ok"))
	expectStatus(t, env.do("POST", "/api/s3/public", user.Token, map[string]any{"bucket": bucket, "prefix": "test.txt"}), 200)
	url := "http://" + env.S3Addr + "/" + bucket + "/test.txt"
	login := func(collection string, u *testUser) *response {
		return env.do("POST", "/api/collections/"+collection+"/auth-with-password", "", map[string]any{"identity": u.Email, "password": testPassword})
	}
	register := func(name string) *response {
		return env.do("POST", "/api/collections/users/records", "", map[string]any{"email": name + "@example.com", "password": testPassword, "passwordConfirm": testPassword})
	}
	normal := func() {
		expectStatus(t, login("users", user), 200)
		expectStatus(t, env.do("POST", "/api/collections/users/auth-refresh", user.Token, nil), 200)
		code, _, _ := publicGet(t, url, nil)
		expectEqual(t, code, 200, "public S3")
		expectEqual(t, string(get(t, key.Client, bucket, "test.txt")), "ok", "regular S3")
	}
	normal()
	userFile := env.do("POST", "/api/files/token", user.Token, nil)
	expectStatus(t, userFile, 200)
	expectStatus(t, register("before"), 200)
	t.Setenv("PB_SUPERUSER_ONLY", "true")
	expectStatus(t, register("during"), 403)
	expectStatus(t, login("users", user), 403)
	expectStatus(t, login("_superusers", env.Super), 200)
	expectStatus(t, env.do("GET", "/api/health", "", nil), 200)
	expectStatus(t, env.do("GET", "/api/collections", env.Super.Token, nil), 200)
	expectStatus(t, env.do("POST", "/api/collections/users/auth-refresh", user.Token, nil), 403)
	adminFile := env.do("POST", "/api/files/token", env.Super.Token, nil)
	expectStatus(t, adminFile, 200)
	const missingFile = "/api/files/users/test/test.txt?token="
	expectStatus(t, env.do("GET", missingFile+userFile.str("token"), "", nil), 403)
	expectStatus(t, env.do("GET", missingFile+adminFile.str("token"), "", nil), 404)
	expectStatus(t, env.do("GET", "/api/collections?token="+adminFile.str("token"), "", nil), 403)
	for _, path := range []string{"/api/mail/status", "/api/collections/users/records", "/api/collections/users/auth-methods", "/api/realtime", "/api/files/users/test/test.txt", "/api/s3/credentials"} {
		for _, token := range []string{"", user.Token} {
			expectStatus(t, env.do("GET", path, token, nil), 403)
		}
	}
	code, _, _ := publicGet(t, url, nil)
	expectEqual(t, code, 403, "restricted S3")
	_, err = key.Client.HeadObject(t.Context(), &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String("test.txt")})
	expect(t, err != nil, "regular key still active")
	mkBucket(t, admin.Client, "admin-only")
	put(t, admin.Client, "admin-only", "admin.txt", []byte("ok"))
	expectEqual(t, string(get(t, admin.Client, "admin-only", "admin.txt")), "ok", "admin S3")
	t.Setenv("PB_SUPERUSER_ONLY", "false")
	normal()
	expectStatus(t, register("during"), 200)
}
