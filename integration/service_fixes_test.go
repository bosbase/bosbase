package integration

import (
	"fmt"
	"net/http"
	"testing"
)

func TestServiceFixes(t *testing.T) {
	env := newEnv(t, envOptions{})

	t.Run("sql: string literals are stored as written", func(t *testing.T) {
		res := env.do("POST", "/api/sql/execute", env.Super.Token, map[string]any{
			"query": "/* c */ select 'Hello {{user}} [[x]] {:y}' as v",
		})
		expectStatus(t, res, http.StatusOK)
		expectEqual(t, fmt.Sprint(res.list("rows")), "[[Hello {{user}} [[x]] {:y}]]", "rows")
	})

	t.Run("vector search: cosine distance and inner product score", func(t *testing.T) {
		for _, metric := range []string{"cosine", "inner_product"} {
			name := "docs_" + metric
			expectStatus(t, env.do("POST", "/api/vectors/collections/"+name, env.Super.Token, map[string]any{"dimension": 3, "distance": metric}), http.StatusCreated)
			for id, vector := range map[string][]float64{"same": {1, 0, 0}, "opposite": {-1, 0, 0}} {
				res := env.do("POST", "/api/vectors/"+name, env.Super.Token, map[string]any{"id": id, "vector": vector})
				expect(t, res.Status < 300, "insert: %s", res)
			}
			filter := map[string]any{"maxDistance": 0.1}
			if metric == "inner_product" {
				filter = map[string]any{"minScore": 0.5}
			}
			filter["queryVector"] = []float64{1, 0, 0}
			res := env.do("POST", "/api/vectors/"+name+"/documents/search", env.Super.Token, filter)
			expectStatus(t, res, http.StatusOK)
			hits := res.list("results")
			expectEqual(t, len(hits), 1, metric+" hits")
			expectEqual(t, fmt.Sprint(asMap(asMap(hits[0])["document"])["id"]), "same", metric+" nearest")
		}
	})

	t.Run("cache: reading doesn't create a cache", func(t *testing.T) {
		expectStatus(t, env.do("GET", "/api/cache/missing/entries/a", env.Super.Token, nil), http.StatusNotFound)
		expectStatus(t, env.do("POST", "/api/cache", env.Super.Token, map[string]any{"name": "missing"}), http.StatusCreated)
	})

	t.Run("imported SQL table with a nullable timestamp", func(t *testing.T) {
		res := env.do("POST", "/api/collections/sql/import", env.Super.Token, map[string]any{"tables": []any{map[string]any{
			"name": "fromsql", "sql": "create table fromsql(id text primary key default md5(random()::text), title text not null, at timestamptz)",
		}}})
		expectStatus(t, res, http.StatusOK)
		created := env.do("POST", "/api/collections/fromsql/records", env.Super.Token, map[string]any{"id": "one", "title": "a"})
		expectStatus(t, created, http.StatusOK)
		expectStatus(t, env.do("PATCH", "/api/collections/fromsql/records/one", env.Super.Token, map[string]any{"at": "2026-01-02 03:04:05.000Z"}), http.StatusOK)
		cleared := env.do("PATCH", "/api/collections/fromsql/records/one", env.Super.Token, map[string]any{"at": ""})
		expectStatus(t, cleared, http.StatusOK)
		expectEqual(t, cleared.str("at"), "", "cleared date")
	})

	t.Run("imported SQL table with other non-text columns", func(t *testing.T) {
		res := env.do("POST", "/api/collections/sql/import", env.Super.Token, map[string]any{"tables": []any{map[string]any{
			"name": "native", "sql": "create table native(id text primary key, title text, ref uuid, tags text[], took interval)",
		}}})
		expectStatus(t, res, http.StatusOK)
		expectStatus(t, env.do("POST", "/api/collections/native/records", env.Super.Token, map[string]any{"id": "one", "title": "a"}), http.StatusOK)
		expectStatus(t, env.do("PATCH", "/api/collections/native/records/one", env.Super.Token, map[string]any{"title": "b"}), http.StatusOK)
	})

	t.Run("cache: an invalid name is a client error", func(t *testing.T) {
		expectStatus(t, env.do("PUT", "/api/cache/x/entries/z", env.Super.Token, map[string]any{"value": 1}), http.StatusBadRequest)
	})

	t.Run("api keys: expiry is bounded", func(t *testing.T) {
		user := env.newUser("keys")
		for _, days := range []int{-1, 200000} {
			expectStatus(t, env.do("POST", "/api/api-keys", user.Token, map[string]any{"name": "x", "expiresDays": days}), http.StatusBadRequest)
		}
	})
}
