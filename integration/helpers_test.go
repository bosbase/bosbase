// Package integration holds the end to end tests of the knowledge vault bulk import,
// the built-in S3 server and the file (storage) API with real users, a real router,
// a PostgreSQL schema per test app and a real S3 server listening on a local port.
//
// The tests are skipped when no PostgreSQL DSN is configured
// (PB_TEST_POSTGRES_URL or SASSPB_POSTGRES_URL).
package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bosbase/bosbase-enterprise/apis"
	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/s3gateway"
	"github.com/bosbase/bosbase-enterprise/tests"
)

const testPassword = "Passw0rd123!"

func requirePostgres(t testing.TB) {
	t.Helper()
	if os.Getenv("PB_TEST_POSTGRES_URL") == "" && os.Getenv("SASSPB_POSTGRES_URL") == "" {
		t.Skip("PB_TEST_POSTGRES_URL or SASSPB_POSTGRES_URL is required")
	}
}

type testUser struct {
	Id    string
	Email string
	Token string
}

type testEnv struct {
	t     testing.TB
	app   *tests.TestApp
	mux   http.Handler
	store *s3gateway.Store

	// S3 server (only when started with withS3)
	S3Addr string
	S3Dir  string
	s3cfg  s3gateway.Config
	cancel func()
	s3done chan struct{}

	cleanupOnce sync.Once

	Super *testUser
}

type envOptions struct {
	s3 bool
	// register starts the S3 server through s3gateway.Register (stopped by the app termination)
	// instead of s3gateway.Run (stopped with the context of the test).
	register bool
	// publicEndpoint is the S3_PUBLIC_ENDPOINT setting
	publicEndpoint string
	// setup runs before the router is built (to register services that bind app hooks).
	setup func(app *tests.TestApp)
}

// newEnv creates a test app (with a fresh PostgreSQL schema), the HTTP router
// and optionally the built-in S3 server listening on a free local port.
func newEnv(t testing.TB, opts envOptions) *testEnv {
	t.Helper()
	requirePostgres(t)

	// like in production, the secrets are encrypted with the app encryption key
	if v, ok := t.(*testing.T); ok {
		v.Setenv("pb_test_env", strings.Repeat("a", 32))
	}

	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatalf("failed to create the test app: %v", err)
	}

	env := &testEnv{t: t, app: app, store: s3gateway.NewStore(app)}
	t.Cleanup(env.cleanupApp)

	if opts.s3 {
		env.S3Addr = freeAddr(t)
		env.S3Dir = t.TempDir()
		env.s3cfg = s3gateway.Config{Addr: env.S3Addr, Dir: env.S3Dir, PublicEndpoint: opts.publicEndpoint}
		if opts.register {
			s3gateway.Register(app, env.store, env.s3cfg)
		}
	}

	if opts.setup != nil {
		opts.setup(app)
	}

	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatalf("failed to create the router: %v", err)
	}

	serveEvent := &core.ServeEvent{App: app, Router: router}
	err = app.OnServe().Trigger(serveEvent, func(e *core.ServeEvent) error {
		mux, err := e.Router.BuildMux()
		env.mux = mux
		return err
	})
	if err != nil {
		t.Fatalf("failed to build the router: %v", err)
	}

	if opts.s3 {
		if !opts.register {
			env.startS3()
		}
		env.waitS3()
	}

	env.Super = env.newAuthRecord(core.CollectionNameSuperusers, "admin@example.com")

	return env
}

func freeAddr(t testing.TB) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	return addr
}

func (env *testEnv) waitS3() {
	env.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		res, err := http.Get("http://" + env.S3Addr + "/_s3_health")
		if err == nil {
			res.Body.Close()
			if res.StatusCode == http.StatusOK && s3gateway.CurrentStatus() != nil {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	env.t.Fatal("the S3 server did not start")
}

// startS3 runs the S3 server until the end of the test (or stopS3).
func (env *testEnv) startS3() {
	ctx, cancel := context.WithCancel(context.Background())
	env.cancel = cancel
	done := make(chan struct{})
	env.s3done = done
	go func() {
		defer close(done)
		_ = s3gateway.Run(ctx, env.app, env.store, env.s3cfg)
	}()
}

// stopS3 stops the S3 server and waits until the port is released.
func (env *testEnv) stopS3() {
	if env.cancel != nil {
		env.cancel()
		env.cancel = nil
	}
	if env.s3done != nil {
		select {
		case <-env.s3done:
		case <-time.After(20 * time.Second):
			env.t.Error("the S3 server did not stop")
		}
		env.s3done = nil
	}
	env.waitStopped()
}

// restartS3 stops the S3 server and starts it again on the same address and directory
// (like a restart of the BosBase process).
func (env *testEnv) restartS3() {
	env.t.Helper()
	env.stopS3()
	env.startS3()
	env.waitS3()
}

func (env *testEnv) waitStopped() {
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", env.S3Addr, 200*time.Millisecond)
		if err != nil && s3gateway.CurrentStatus() == nil {
			return
		}
		if conn != nil {
			conn.Close()
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// cleanupApp terminates the test app once (it triggers OnTerminate, which stops a
// server started with s3gateway.Register).
func (env *testEnv) cleanupApp() {
	env.cleanupOnce.Do(func() {
		env.stopS3()
		env.app.Cleanup()
	})
}

func (env *testEnv) newAuthRecord(collection, email string) *testUser {
	env.t.Helper()
	col, err := env.app.FindCollectionByNameOrId(collection)
	if err != nil {
		env.t.Fatal(err)
	}
	rec := core.NewRecord(col)
	rec.SetEmail(email)
	rec.SetPassword(testPassword)
	if collection != core.CollectionNameSuperusers {
		rec.SetVerified(true)
	}
	if err := env.app.Save(rec); err != nil {
		env.t.Fatalf("failed to create %s: %v", email, err)
	}
	token, err := rec.NewAuthToken()
	if err != nil {
		env.t.Fatal(err)
	}
	return &testUser{Id: rec.Id, Email: email, Token: token}
}

// newUser creates a regular BosBase user.
func (env *testEnv) newUser(name string) *testUser {
	return env.newAuthRecord("users", name+"@example.com")
}

// response is a decoded HTTP response.
type response struct {
	Status int
	Body   map[string]any
	Raw    []byte
}

func (r *response) str(key string) string {
	v, _ := r.Body[key].(string)
	return v
}

func (r *response) list(key string) []any {
	v, _ := r.Body[key].([]any)
	return v
}

func (r *response) String() string { return fmt.Sprintf("%d %s", r.Status, string(r.Raw)) }

// do sends a JSON request to the BosBase router.
func (env *testEnv) do(method, path, token string, body any) *response {
	env.t.Helper()
	var reader io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		reader = strings.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			env.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}

	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)

	res := &response{Status: rec.Code, Raw: rec.Body.Bytes()}
	_ = json.Unmarshal(res.Raw, &res.Body)
	return res
}

// doRaw sends a request with a raw body and content type.
func (env *testEnv) doRaw(method, path, token, contentType string, body []byte) *response {
	env.t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)
	res := &response{Status: rec.Code, Raw: rec.Body.Bytes()}
	_ = json.Unmarshal(res.Raw, &res.Body)
	return res
}

// mcp calls an MCP tool and returns its (structured) result and the isError flag.
func (env *testEnv) mcp(token, tool string, args map[string]any) (map[string]any, bool, string) {
	env.t.Helper()
	res := env.do(http.MethodPost, "/api/mcp", token, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  map[string]any{"name": tool, "arguments": args},
	})
	if res.Status != http.StatusOK {
		env.t.Fatalf("MCP call %s failed: %s", tool, res)
	}
	if rpcErr, ok := res.Body["error"]; ok {
		return nil, true, fmt.Sprint(rpcErr)
	}
	result, _ := res.Body["result"].(map[string]any)
	isError, _ := result["isError"].(bool)
	text := ""
	if content, ok := result["content"].([]any); ok && len(content) > 0 {
		text, _ = content[0].(map[string]any)["text"].(string)
	}
	structured, _ := result["structuredContent"].(map[string]any)
	if structured == nil && !isError {
		structured = map[string]any{}
		_ = json.Unmarshal([]byte(text), &structured)
	}
	return structured, isError, text
}

// ---------------------------------------------------------------------
// assertions
// ---------------------------------------------------------------------

func expectStatus(t testing.TB, res *response, want int) {
	t.Helper()
	if res.Status != want {
		t.Fatalf("expected status %d, got %s", want, res)
	}
}

func expect(t testing.TB, cond bool, format string, args ...any) {
	t.Helper()
	if !cond {
		t.Fatalf(format, args...)
	}
}

func expectEqual[T comparable](t testing.TB, got, want T, what string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: expected %v, got %v", what, want, got)
	}
}

// asMap converts an arbitrary JSON value to an object.
func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	if m == nil {
		return map[string]any{}
	}
	return m
}

func asInt(v any) int {
	f, _ := v.(float64)
	return int(f)
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	return json.NewDecoder(r.Body).Decode(dst)
}

func encodeJSON(w http.ResponseWriter, v any) error {
	return json.NewEncoder(w).Encode(v)
}
