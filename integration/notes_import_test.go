package integration

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

type noteIn = map[string]any

func importNotes(env *testEnv, token, project string, notes []noteIn, extra map[string]any) *response {
	env.t.Helper()
	body := map[string]any{"notes": notes}
	if project != "" {
		body["project"] = project
	}
	for k, v := range extra {
		body[k] = v
	}
	return env.do(http.MethodPost, "/api/notes/import", token, body)
}

func statusOf(res *response, path string) string {
	for _, r := range res.list("results") {
		m := asMap(r)
		if m["path"] == path {
			s, _ := m["status"].(string)
			return s
		}
	}
	return ""
}

func resultOf(res *response, path string) map[string]any {
	for _, r := range res.list("results") {
		m := asMap(r)
		if m["path"] == path {
			return m
		}
	}
	return nil
}

func TestNotesImport(t *testing.T) {
	env := newEnv(t, envOptions{})
	alice, bob := env.newUser("alice"), env.newUser("bob")

	t.Run("requires authentication", func(t *testing.T) {
		res := importNotes(env, "", "v", []noteIn{{"path": "a.md", "content": "x"}}, nil)
		expectStatus(t, res, http.StatusUnauthorized)
	})

	t.Run("creates the notes and reports a status per note", func(t *testing.T) {
		res := importNotes(env, alice.Token, "basic", []noteIn{
			{"path": "a.md", "content": "# A\nsee [[B]] #idea"},
			{"path": "folder/B.md", "content": "---\nstatus: done\n---\n# B\nback to [[A]]"},
			{"path": "folder/sub/C", "content": "plain text without extension"},
		}, nil)
		expectStatus(t, res, http.StatusOK)
		expectEqual(t, asInt(res.Body["total"]), 3, "total")
		expectEqual(t, asInt(res.Body["created"]), 3, "created")
		expectEqual(t, asInt(res.Body["failed"]), 0, "failed")
		expectEqual(t, res.str("project"), "basic", "project")
		expectEqual(t, statusOf(res, "a.md"), "created", "a.md")
		expectEqual(t, statusOf(res, "folder/B.md"), "created", "B.md")
		// the .md extension is added
		expectEqual(t, statusOf(res, "folder/sub/C.md"), "created", "C.md")
		expectEqual(t, asInt(resultOf(res, "a.md")["links"]), 1, "links of a.md")
	})

	t.Run("links are resolved whatever the order, also across batches", func(t *testing.T) {
		// A links to B which is imported later (even in another call)
		first := importNotes(env, alice.Token, "order", []noteIn{{"path": "A.md", "content": "links to [[Later]]"}}, nil)
		expectStatus(t, first, http.StatusOK)

		read := env.do(http.MethodGet, "/api/notes/read?project=order&path=A.md", alice.Token, nil)
		expectStatus(t, read, http.StatusOK)
		unresolved := fmt.Sprint(read.Body["links"])
		expect(t, strings.Contains(unresolved, "Later"), "the link should be listed: %s", read)

		second := importNotes(env, alice.Token, "order", []noteIn{{"path": "notes/Later.md", "content": "# Later"}}, nil)
		expectStatus(t, second, http.StatusOK)

		back := env.do(http.MethodGet, "/api/notes/backlinks?project=order&path=notes/Later.md", alice.Token, nil)
		expectStatus(t, back, http.StatusOK)
		backlinks := back.list("backlinks")
		expectEqual(t, len(backlinks), 1, "backlinks of Later")
		expectEqual(t, asMap(backlinks[0])["path"], any("A.md"), "backlink path")
	})

	t.Run("re-importing is idempotent and changes are versioned", func(t *testing.T) {
		notes := []noteIn{{"path": "idem.md", "content": "# One"}}
		expectEqual(t, asInt(importNotes(env, alice.Token, "idem", notes, nil).Body["created"]), 1, "created")

		again := importNotes(env, alice.Token, "idem", notes, nil)
		expectEqual(t, asInt(again.Body["unchanged"]), 1, "unchanged")
		expectEqual(t, statusOf(again, "idem.md"), "unchanged", "status")

		changed := importNotes(env, alice.Token, "idem", []noteIn{{"path": "idem.md", "content": "# Two"}}, nil)
		expectEqual(t, asInt(changed.Body["updated"]), 1, "updated")
		expectEqual(t, statusOf(changed, "idem.md"), "updated", "status")

		read := env.do(http.MethodGet, "/api/notes/read?project=idem&path=idem.md", alice.Token, nil)
		expectStatus(t, read, http.StatusOK)
		expect(t, strings.Contains(string(read.Raw), "# Two"), "the content should be updated: %s", read)

		// the previous content is kept in the version history
		hist, isErr, text := env.mcp(alice.Token, "note_history", map[string]any{"project": "idem", "path": "idem.md"})
		expect(t, !isErr, "note_history failed: %s", text)
		expect(t, strings.Contains(text, "version"), "the history should list versions: %s", text)
		_ = hist
	})

	t.Run("onConflict skip keeps the existing notes", func(t *testing.T) {
		importNotes(env, alice.Token, "skip", []noteIn{{"path": "keep.md", "content": "original"}}, nil)
		res := importNotes(env, alice.Token, "skip", []noteIn{
			{"path": "keep.md", "content": "overwritten?"},
			{"path": "new.md", "content": "brand new"},
		}, map[string]any{"onConflict": "skip"})
		expectStatus(t, res, http.StatusOK)
		expectEqual(t, statusOf(res, "keep.md"), "skipped", "keep.md")
		expectEqual(t, statusOf(res, "new.md"), "created", "new.md")
		expectEqual(t, asInt(res.Body["skipped"]), 1, "skipped")

		read := env.do(http.MethodGet, "/api/notes/read?project=skip&path=keep.md", alice.Token, nil)
		expect(t, strings.Contains(string(read.Raw), "original") && !strings.Contains(string(read.Raw), "overwritten?"), "the note must be kept: %s", read)
	})

	t.Run("one invalid note never aborts the batch", func(t *testing.T) {
		res := importNotes(env, alice.Token, "partial", []noteIn{
			{"path": "ok1.md", "content": "fine"},
			{"path": "", "content": "no path"},
			{"path": "nocontent.md"},
			{"path": "ok1.md", "content": "duplicate in the batch"},
			{"path": "toolong.md", "content": strings.Repeat("x", 100001)},
			{"path": "ok2.md", "content": "fine too"},
		}, nil)
		expectStatus(t, res, http.StatusOK)
		expectEqual(t, asInt(res.Body["created"]), 2, "created")
		expectEqual(t, asInt(res.Body["failed"]), 4, "failed")
		expectEqual(t, statusOf(res, "ok2.md"), "created", "ok2.md")
		expectEqual(t, statusOf(res, "nocontent.md"), "failed", "nocontent.md")
		expectEqual(t, statusOf(res, "toolong.md"), "failed", "toolong.md")
		// the results keep the order of the input
		results := res.list("results")
		expectEqual(t, len(results), 6, "results")
		expectEqual(t, asMap(results[0])["status"], any("created"), "first")
		expectEqual(t, asMap(results[3])["status"], any("failed"), "duplicate")
		expect(t, strings.Contains(fmt.Sprint(asMap(results[3])["error"]), "duplicate"), "duplicate error: %v", results[3])
	})

	t.Run("paths can't escape the vault", func(t *testing.T) {
		res := importNotes(env, alice.Token, "paths", []noteIn{
			{"path": "../../etc/passwd", "content": "x"},
			{"path": "/abs/slash.md", "content": "x"},
			{"path": `win\\dows\\note.md`, "content": "x"},
		}, nil)
		expectStatus(t, res, http.StatusOK)
		expectEqual(t, statusOf(res, "etc/passwd.md"), "created", "traversal normalized inside the vault")
		expectEqual(t, statusOf(res, "abs/slash.md"), "created", "absolute path normalized")
		expectEqual(t, statusOf(res, "win/dows/note.md"), "created", "backslashes normalized")
	})

	t.Run("request validation", func(t *testing.T) {
		expectStatus(t, importNotes(env, alice.Token, "v", []noteIn{}, nil), http.StatusBadRequest)

		tooMany := make([]noteIn, 201)
		for i := range tooMany {
			tooMany[i] = noteIn{"path": fmt.Sprintf("n%d.md", i), "content": "x"}
		}
		res := importNotes(env, alice.Token, "v", tooMany, nil)
		expectStatus(t, res, http.StatusBadRequest)
		expect(t, strings.Contains(string(res.Raw), "Too many notes"), "unexpected error: %s", res)

		res = importNotes(env, alice.Token, "v", []noteIn{{"path": "a.md", "content": "x"}}, map[string]any{"onConflict": "explode"})
		expectStatus(t, res, http.StatusBadRequest)

		res = env.do(http.MethodPost, "/api/notes/import", alice.Token, "{not json")
		expectStatus(t, res, http.StatusBadRequest)

		// the total size is limited (16MB) even when every note is within its own limit
		big := make([]noteIn, 0, 200)
		for i := 0; i < 170; i++ {
			big = append(big, noteIn{"path": fmt.Sprintf("big%d.md", i), "content": strings.Repeat("y", 99000)})
		}
		res = importNotes(env, alice.Token, "v", big, nil)
		expectStatus(t, res, http.StatusBadRequest)
		expect(t, strings.Contains(string(res.Raw), "too large"), "unexpected error: %s", res)
	})

	t.Run("frontmatter, tags and explicit tags are indexed", func(t *testing.T) {
		importNotes(env, alice.Token, "meta", []noteIn{
			{"path": "t1.md", "content": "---\nstatus: active\ntags: [alpha]\n---\n# T1 #beta"},
			{"path": "t2.md", "content": "# T2", "tags": []string{"manual"}, "metadata": map[string]any{"source": "obsidian"}},
			{"path": "t3.md", "content": "---\nstatus: done\n---\n# T3"},
		}, nil)

		byProp := env.do(http.MethodGet, "/api/notes?project=meta&tags=beta", alice.Token, nil)
		expectStatus(t, byProp, http.StatusOK)
		expectEqual(t, asInt(byProp.Body["total"]), 1, "notes tagged #beta")

		manual := env.do(http.MethodGet, "/api/notes?project=meta&tags=manual", alice.Token, nil)
		expectEqual(t, asInt(manual.Body["total"]), 1, "notes with the explicit tag")

		tags := env.do(http.MethodGet, "/api/notes/tags?project=meta", alice.Token, nil)
		expectStatus(t, tags, http.StatusOK)
		for _, want := range []string{"alpha", "beta", "manual"} {
			expect(t, strings.Contains(string(tags.Raw), want), "tag %q missing: %s", want, tags)
		}

		props, isErr, text := env.mcp(alice.Token, "note_list", map[string]any{"project": "meta", "properties": map[string]any{"status": "done"}})
		expect(t, !isErr, "note_list failed: %s", text)
		expectEqual(t, asInt(props["total"]), 1, "notes with status done")
	})

	t.Run("a vault is isolated between users", func(t *testing.T) {
		importNotes(env, alice.Token, "private", []noteIn{{"path": "secret.md", "content": "alice only [[bob-note]]"}}, nil)

		// bob sees nothing of alice
		list := env.do(http.MethodGet, "/api/notes?project=private", bob.Token, nil)
		expectStatus(t, list, http.StatusOK)
		expectEqual(t, asInt(list.Body["total"]), 0, "notes visible to bob")

		read := env.do(http.MethodGet, "/api/notes/read?project=private&path=secret.md", bob.Token, nil)
		expectEqual(t, read.Status, http.StatusNotFound, "bob reads alice's note")

		del := env.do(http.MethodDelete, "/api/notes?project=private&path=secret.md", bob.Token, nil)
		expectEqual(t, del.Status, http.StatusNotFound, "bob deletes alice's note")

		// the same path can exist in both vaults, wikilinks only resolve inside the own vault
		bobImport := importNotes(env, bob.Token, "private", []noteIn{
			{"path": "secret.md", "content": "bob's own note"},
			{"path": "bob-note.md", "content": "# bob-note"},
		}, nil)
		expectEqual(t, asInt(bobImport.Body["created"]), 2, "bob created")

		back := env.do(http.MethodGet, "/api/notes/backlinks?project=private&path=bob-note.md", bob.Token, nil)
		expectEqual(t, len(back.list("backlinks")), 0, "alice's link must not resolve to bob's note")

		aliceRead := env.do(http.MethodGet, "/api/notes/read?project=private&path=secret.md", alice.Token, nil)
		expect(t, strings.Contains(string(aliceRead.Raw), "alice only"), "alice's note must be untouched: %s", aliceRead)

		// search and graph of bob don't leak the notes of alice
		graph := env.do(http.MethodGet, "/api/notes/graph?project=private", bob.Token, nil)
		expectStatus(t, graph, http.StatusOK)
		expect(t, !strings.Contains(string(graph.Raw), "alice only"), "the graph leaks alice's content: %s", graph)
	})

	t.Run("a user can't import into another user's space or the shared knowledge base", func(t *testing.T) {
		// the superuser only arguments are ignored/rejected for regular users
		res := importNotes(env, bob.Token, "x", []noteIn{{"path": "s.md", "content": "x"}}, map[string]any{"shared": true})
		if res.Status == http.StatusOK {
			// the argument is ignored: the note must be in bob's private vault, not public
			read := env.do(http.MethodGet, "/api/notes/read?project=x&path=s.md", alice.Token, nil)
			expectEqual(t, read.Status, http.StatusNotFound, "alice must not see bob's note")
		}

		res = importNotes(env, bob.Token, "x", []noteIn{{"path": "o.md", "content": "x"}}, map[string]any{"ownerId": alice.Id})
		read := env.do(http.MethodGet, "/api/notes/read?project=x&path=o.md", alice.Token, nil)
		expectEqual(t, read.Status, http.StatusNotFound, "ownerId must not let bob write into alice's vault")
		_ = res
	})

	t.Run("superusers can import into the public knowledge base and everyone reads it", func(t *testing.T) {
		res := importNotes(env, env.Super.Token, "docs", []noteIn{
			{"path": "guide.md", "content": "# Public guide"},
		}, map[string]any{"shared": true})
		expectStatus(t, res, http.StatusOK)
		expectEqual(t, asInt(res.Body["created"]), 1, "created")

		list := env.do(http.MethodGet, "/api/notes?project=docs&includeShared=true", alice.Token, nil)
		expectStatus(t, list, http.StatusOK)
		expectEqual(t, asInt(list.Body["total"]), 1, "public notes visible to alice")

		// regular users can't modify it
		del := env.do(http.MethodDelete, "/api/notes?project=docs&path=guide.md", alice.Token, nil)
		expectEqual(t, del.Status, http.StatusNotFound, "alice deletes a public note")
	})

	t.Run("superusers can import into the vault of a user", func(t *testing.T) {
		res := importNotes(env, env.Super.Token, "migrated", []noteIn{{"path": "m.md", "content": "# Migrated"}}, map[string]any{"ownerId": bob.Id})
		expectStatus(t, res, http.StatusOK)
		read := env.do(http.MethodGet, "/api/notes/read?project=migrated&path=m.md", bob.Token, nil)
		expectStatus(t, read, http.StatusOK)
		other := env.do(http.MethodGet, "/api/notes/read?project=migrated&path=m.md", alice.Token, nil)
		expectEqual(t, other.Status, http.StatusNotFound, "alice must not see it")
	})

	t.Run("a full vault: 200 notes in one call, graph and search work", func(t *testing.T) {
		notes := make([]noteIn, 200)
		for i := range notes {
			next := (i + 1) % 200
			notes[i] = noteIn{
				"path":    fmt.Sprintf("area%d/note%d.md", i%5, i),
				"content": fmt.Sprintf("# Note %d\nnext: [[note%d]] #batch", i, next),
			}
		}
		res := importNotes(env, alice.Token, "large", notes, nil)
		expectStatus(t, res, http.StatusOK)
		expectEqual(t, asInt(res.Body["created"]), 200, "created")
		expectEqual(t, asInt(res.Body["failed"]), 0, "failed")

		list := env.do(http.MethodGet, "/api/notes?project=large&limit=500&folder=area1", alice.Token, nil)
		expectStatus(t, list, http.StatusOK)
		expectEqual(t, asInt(list.Body["total"]), 40, "notes in area1")

		graph, isErr, text := env.mcp(alice.Token, "note_graph", map[string]any{"project": "large"})
		expect(t, !isErr, "note_graph failed: %s", text)
		expectEqual(t, len(graph["nodes"].([]any)), 200, "graph nodes")
		// every note links to the next one (a ring): 200 edges and no orphan
		expectEqual(t, len(graph["edges"].([]any)), 200, "graph edges")
		expectEqual(t, len(graph["orphans"].([]any)), 0, "orphans")
	})

	t.Run("works through the MCP tool and the tool is listed", func(t *testing.T) {
		list := env.do(http.MethodPost, "/api/mcp", alice.Token, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
		expectStatus(t, list, http.StatusOK)
		expect(t, strings.Contains(string(list.Raw), `"note_import"`), "note_import must be listed")

		out, isErr, text := env.mcp(alice.Token, "note_import", map[string]any{
			"project": "viamcp",
			"notes": []any{
				map[string]any{"path": "one.md", "content": "# One [[two]]"},
				map[string]any{"path": "two.md", "content": "# Two"},
			},
		})
		expect(t, !isErr, "note_import failed: %s", text)
		expectEqual(t, asInt(out["created"]), 2, "created")

		// an invalid call is reported as a tool error, not a protocol error
		_, isErr, text = env.mcp(alice.Token, "note_import", map[string]any{"project": "viamcp"})
		expect(t, isErr && strings.Contains(text, "notes is required"), "expected a tool error, got %q", text)

		// what was imported over MCP can be read over HTTP and the other way round
		read := env.do(http.MethodGet, "/api/notes/read?project=viamcp&path=one.md", alice.Token, nil)
		expectStatus(t, read, http.StatusOK)

		httpImport := importNotes(env, alice.Token, "viamcp", []noteIn{{"path": "three.md", "content": "# Three [[one]]"}}, nil)
		expectStatus(t, httpImport, http.StatusOK)
		note, isErr, text := env.mcp(alice.Token, "note_read", map[string]any{"project": "viamcp", "path": "one"})
		expect(t, !isErr, "note_read failed: %s", text)
		expect(t, strings.Contains(fmt.Sprint(note["backlinks"]), "three"), "three.md must link to one.md: %v", note["backlinks"])
	})

	t.Run("the other note endpoints", func(t *testing.T) {
		importNotes(env, alice.Token, "api", []noteIn{
			{"path": "x/First.md", "content": "# First\nabout kittens and cats"},
			{"path": "x/Second.md", "content": "# Second\nlinks to [[First]]"},
		}, nil)

		// write (PUT) append
		put := env.do(http.MethodPut, "/api/notes", alice.Token, map[string]any{"project": "api", "path": "x/First.md", "content": "appended line", "mode": "append"})
		expectStatus(t, put, http.StatusOK)
		read := env.do(http.MethodGet, "/api/notes/read?project=api&path=x/First.md", alice.Token, nil)
		expect(t, strings.Contains(string(read.Raw), "appended line"), "append mode: %s", read)

		// move rewrites the links of the other notes
		mv := env.do(http.MethodPost, "/api/notes/move", alice.Token, map[string]any{"project": "api", "path": "x/First.md", "newPath": "y/Renamed.md"})
		expectStatus(t, mv, http.StatusOK)
		second := env.do(http.MethodGet, "/api/notes/read?project=api&path=x/Second.md", alice.Token, nil)
		expect(t, strings.Contains(string(second.Raw), "Renamed"), "links must follow the rename: %s", second)

		// list with a missing note, delete and 404
		expectStatus(t, env.do(http.MethodGet, "/api/notes/read?project=api&path=missing.md", alice.Token, nil), http.StatusNotFound)
		expectStatus(t, env.do(http.MethodDelete, "/api/notes?project=api&path=y/Renamed.md", alice.Token, nil), http.StatusOK)
		expectStatus(t, env.do(http.MethodGet, "/api/notes/read?project=api&path=y/Renamed.md", alice.Token, nil), http.StatusNotFound)

		// associate and suggest-links work without an embedding provider
		assoc := env.do(http.MethodGet, "/api/notes/associate?project=api&q=kittens", alice.Token, nil)
		expectStatus(t, assoc, http.StatusOK)
		sugg := env.do(http.MethodPost, "/api/notes/suggest-links", alice.Token, map[string]any{"project": "api"})
		expectStatus(t, sugg, http.StatusOK)
	})
}

// TestNotesImportEmbeddings checks that a batch is embedded with one provider call.
func TestNotesImportEmbeddings(t *testing.T) {
	env := newEnv(t, envOptions{})
	alice := env.newUser("alice")

	var calls, inputs atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input []string `json:"input"`
		}
		_ = decodeJSON(r, &req)
		calls.Add(1)
		inputs.Add(int32(len(req.Input)))
		data := make([]map[string]any, len(req.Input))
		for i := range req.Input {
			data[i] = map[string]any{"index": i, "embedding": []float64{float64(i + 1), 0.5, 0.25, 0.125}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = encodeJSON(w, map[string]any{"data": data, "model": "fake-embed"})
	}))
	defer provider.Close()

	t.Setenv("BOSBASE_ALLOW_PRIVATE_UPSTREAMS", "true")
	create := env.do(http.MethodPost, "/api/embedding/providers", env.Super.Token, map[string]any{
		"name": "fake", "type": "openai", "baseUrl": provider.URL, "apiKey": "k", "model": "fake-embed", "isDefault": true,
	})
	expectStatus(t, create, http.StatusOK)

	notes := make([]noteIn, 30)
	for i := range notes {
		notes[i] = noteIn{"path": fmt.Sprintf("e%d.md", i), "content": fmt.Sprintf("# Embedded %d", i)}
	}
	base := calls.Load()
	res := importNotes(env, alice.Token, "emb", notes, nil)
	expectStatus(t, res, http.StatusOK)
	expectEqual(t, asInt(res.Body["created"]), 30, "created")
	expect(t, res.Body["warning"] == nil, "unexpected warning: %v", res.Body["warning"])
	expectEqual(t, int(calls.Load()-base), 1, "provider calls for 30 notes")
	expectEqual(t, int(inputs.Load()), 30, "embedded texts")

	read := env.do(http.MethodGet, "/api/notes?project=emb&limit=5", alice.Token, nil)
	expectStatus(t, read, http.StatusOK)

	// unchanged notes are not embedded again
	before := calls.Load()
	again := importNotes(env, alice.Token, "emb", notes, nil)
	expectEqual(t, asInt(again.Body["unchanged"]), 30, "unchanged")
	expectEqual(t, calls.Load(), before, "provider calls when nothing changed")
}

// TestNotesImportEmbeddingFailure: a failing provider must not lose the notes.
func TestNotesImportEmbeddingFailure(t *testing.T) {
	env := newEnv(t, envOptions{})
	alice := env.newUser("alice")

	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer provider.Close()

	t.Setenv("BOSBASE_ALLOW_PRIVATE_UPSTREAMS", "true")
	expectStatus(t, env.do(http.MethodPost, "/api/embedding/providers", env.Super.Token, map[string]any{
		"name": "broken", "type": "openai", "baseUrl": provider.URL, "apiKey": "k", "model": "m", "isDefault": true,
	}), http.StatusOK)

	notes := []noteIn{{"path": "a.md", "content": "# A"}, {"path": "b.md", "content": "# B"}, {"path": "c.md", "content": "# C"}}
	base := calls.Load()
	res := importNotes(env, alice.Token, "fail", notes, nil)
	expectStatus(t, res, http.StatusOK)
	expectEqual(t, asInt(res.Body["created"]), 3, "created")
	expect(t, strings.Contains(fmt.Sprint(res.Body["warning"]), "Embedding failed"), "a warning is expected: %v", res.Body["warning"])
	// no repeated slow calls per note once the batch embedding failed
	expect(t, int(calls.Load()-base) <= 2, "too many provider calls after a failure: %d", calls.Load()-base)

	read := env.do(http.MethodGet, "/api/notes/read?project=fail&path=a.md", alice.Token, nil)
	expectStatus(t, read, http.StatusOK)
}
