package router_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bosbase/bosbase-enterprise/tools/router"
)

// The catch-all route added by BuildMux must not conflict with a wildcard route of the root (static files).
func TestBuildMuxWithRootWildcard(t *testing.T) {
	r := router.NewRouter(func(w http.ResponseWriter, req *http.Request) (*router.Event, router.EventCleanupFunc) {
		return &router.Event{Response: w, Request: req}, nil
	})
	r.GET("/{path...}", func(e *router.Event) error { return e.String(http.StatusOK, "static") })

	mux, err := r.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/", http.StatusOK},
		{http.MethodGet, "/a/b", http.StatusOK},
		{http.MethodPost, "/a", http.StatusNotFound},
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
		if rec.Code != c.status {
			t.Errorf("%s %s: status %d, want %d", c.method, c.path, rec.Code, c.status)
		}
	}
}
