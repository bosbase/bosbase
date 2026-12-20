package integration

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func attachmentResults(t *testing.T, out map[string]any) map[string]map[string]any {
	t.Helper()
	m := map[string]map[string]any{}
	items, _ := out["results"].([]any)
	for _, it := range items {
		r := asMap(it)
		if _, ok := m[fmt.Sprint(r["path"])]; !ok {
			m[fmt.Sprint(r["path"])] = r
		}
	}
	return m
}

func TestNotesAttachments(t *testing.T) {
	env := newEnv(t, envOptions{s3: true})
	alice, bob := env.newUser("alice"), env.newUser("bob")
	base := "http://" + env.S3Addr

	files := []any{
		map[string]any{"path": "assets/diagram.png", "contentBase64": b64("PNG-DATA-1")},
		map[string]any{"path": "Pasted image 20240101.png", "contentBase64": b64("PNG-DATA-2")},
		map[string]any{"path": "docs/Spec Sheet.pdf", "contentBase64": b64("PDF-DATA")},
		map[string]any{"path": "notes/readme.md", "contentBase64": b64("# not an attachment")},
		map[string]any{"path": ".obsidian/app.json", "contentBase64": b64("{}")},
		map[string]any{"path": "../escape.png", "contentBase64": b64("x")},
		map[string]any{"path": "bad.png", "contentBase64": "***not base64***"},
		map[string]any{"path": "assets/diagram.png", "contentBase64": b64("dup")},
	}

	t.Run("private import, skips and failures are reported per file", func(t *testing.T) {
		out, isErr, text := env.mcp(alice.Token, "note_attachment_import", map[string]any{"project": "vault", "files": files})
		expect(t, !isErr, "import failed: %s", text)
		r := attachmentResults(t, out)
		expectEqual(t, fmt.Sprint(r["assets/diagram.png"]["status"]), "created", "diagram")
		expectEqual(t, fmt.Sprint(r["Pasted image 20240101.png"]["status"]), "created", "pasted")
		expectEqual(t, fmt.Sprint(r["docs/Spec Sheet.pdf"]["status"]), "created", "pdf")
		expectEqual(t, fmt.Sprint(r["notes/readme.md"]["status"]), "skipped", "markdown")
		expectEqual(t, fmt.Sprint(r[".obsidian/app.json"]["status"]), "skipped", ".obsidian")
		expectEqual(t, fmt.Sprint(r["bad.png"]["status"]), "failed", "bad base64")
		expectEqual(t, asInt(out["created"]), 4, "created (3 files and the traversal path made safe)")
		expectEqual(t, asInt(out["failed"]), 2, "failed (base64, duplicate)")
		esc := attachmentResults(t, out)["escape.png"]
		expect(t, esc != nil && strings.HasPrefix(fmt.Sprint(esc["key"]), "u/"+alice.Id+"/notes/vault/escape.png"), "traversal must stay inside the project: %v", esc)
		key := fmt.Sprint(r["assets/diagram.png"]["key"])
		expect(t, strings.HasPrefix(key, "u/"+alice.Id+"/notes/vault/assets/diagram.png"), "key %s", key)
		expect(t, out["public"] == nil && r["assets/diagram.png"]["url"] == nil, "nothing must be public by default")
		code, _, _ := publicGet(t, base+"/bosbase/"+key, nil)
		expectEqual(t, code, http.StatusForbidden, "private attachment")
	})

	t.Run("re-importing is idempotent and changes are updated in place", func(t *testing.T) {
		out, _, text := env.mcp(alice.Token, "note_attachment_import", map[string]any{"project": "vault", "files": files[:3]})
		expectEqual(t, asInt(out["unchanged"]), 3, "unchanged: "+text)
		changed := []any{map[string]any{"path": "assets/diagram.png", "contentBase64": b64("PNG-DATA-NEW")}}
		out, _, text = env.mcp(alice.Token, "note_attachment_import", map[string]any{"project": "vault", "files": changed})
		expectEqual(t, asInt(out["updated"]), 1, "updated: "+text)
		list, _, _ := env.mcp(alice.Token, "storage_objects", map[string]any{"action": "list", "search": "diagram.png"})
		expectEqual(t, asInt(list["totalItems"]), 1, "no duplicated history rows")
		diagram := fmt.Sprint(attachmentResults(t, out)["assets/diagram.png"]["id"])
		read, _, _ := env.mcp(alice.Token, "storage_objects", map[string]any{"action": "read", "id": diagram})
		expectEqual(t, fmt.Sprint(read["content"]), "PNG-DATA-NEW", "content")
	})

	var diagramURL string
	t.Run("public attachments can be downloaded by anybody", func(t *testing.T) {
		out, isErr, text := env.mcp(alice.Token, "note_attachment_import", map[string]any{"project": "vault", "files": []any{
			map[string]any{"path": "assets/diagram.png", "contentBase64": b64("PNG-DATA-NEW")},
			files[1], files[2]}, "public": true})
		expect(t, !isErr, "import: %s", text)
		expectEqual(t, out["public"], any(true), "public flag: "+text)
		r := attachmentResults(t, out)
		diagramURL = fmt.Sprint(r["assets/diagram.png"]["url"])
		code, body, _ := publicGet(t, diagramURL, nil)
		expectEqual(t, code, http.StatusOK, "public attachment")
		expectEqual(t, body, "PNG-DATA-NEW", "public body")
		spec := fmt.Sprint(r["docs/Spec Sheet.pdf"]["url"])
		expect(t, strings.Contains(spec, "Spec%20Sheet.pdf"), "the url must be escaped: %s", spec)
		code, body, _ = publicGet(t, spec, nil)
		expectEqual(t, code, http.StatusOK, "public pdf")
		expectEqual(t, body, "PDF-DATA", "pdf body")
		// the rest of the user's files stay private
		up, _, _ := env.mcp(alice.Token, "storage_upload", map[string]any{"filename": "private.txt", "text": "mine"})
		code, _, _ = publicGet(t, base+"/bosbase/"+fmt.Sprint(up["key"]), nil)
		expectEqual(t, code, http.StatusForbidden, "other files stay private")
	})

	t.Run("note_import rewrites the references to the public attachments", func(t *testing.T) {
		notes := []any{
			map[string]any{"path": "journal/today.md", "content": strings.Join([]string{
				"# Today",
				"![[diagram.png]]",
				"![[diagram.png|300]] and ![[assets/diagram.png|My diagram]]",
				"![[Pasted image 20240101.png]]",
				"See [[Spec Sheet.pdf]] and ![[Spec Sheet.pdf]] and [[today]]",
				"![alt text](../assets/diagram.png)",
				"![space](../Pasted%20image%2020240101.png)",
				"![remote](https://example.com/a.png) [site](https://example.com)",
				"![[missing.png]] ![gone](gone.jpg)",
				"```",
				"![[diagram.png]] stays in code",
				"```",
			}, "\n")},
		}
		out, isErr, text := env.mcp(alice.Token, "note_import", map[string]any{"project": "vault", "notes": notes, "rewriteAttachments": true})
		expect(t, !isErr, "import: %s", text)
		expectEqual(t, asInt(out["created"]), 1, "created: "+text)
		expect(t, asInt(out["attachmentsRewritten"]) >= 8, "rewritten %v: %s", out["attachmentsRewritten"], text)
		un := fmt.Sprint(out["unresolvedAttachments"])
		expect(t, strings.Contains(un, "missing.png") && strings.Contains(un, "gone.jpg"), "unresolved: %s", un)

		read, isErr, text := env.mcp(alice.Token, "note_read", map[string]any{"path": "journal/today.md", "project": "vault"})
		expect(t, !isErr, "read: %s", text)
		content := fmt.Sprint(read["content"])
		expect(t, strings.Contains(content, "![diagram.png]("+diagramURL+")"), "embed not rewritten:\n%s", content)
		expect(t, strings.Contains(content, "![My diagram]("+diagramURL+")"), "alias not used as alt:\n%s", content)
		expect(t, strings.Contains(content, "![alt text]("+diagramURL+")"), "markdown image not rewritten:\n%s", content)
		expect(t, strings.Contains(content, "[Spec Sheet.pdf](") && strings.Contains(content, "Spec%20Sheet.pdf)"), "pdf link not rewritten:\n%s", content)
		expect(t, strings.Contains(content, "![remote](https://example.com/a.png)"), "remote image changed:\n%s", content)
		expect(t, strings.Contains(content, "![[missing.png]]") && strings.Contains(content, "![gone](gone.jpg)"), "unresolved changed:\n%s", content)
		expect(t, strings.Contains(content, "```\n![[diagram.png]] stays in code\n```"), "code block changed:\n%s", content)
		expect(t, strings.Contains(content, "[[today]]"), "note link changed:\n%s", content)

		// every rewritten link works without a login
		for _, line := range strings.Split(content, "\n") {
			if i := strings.Index(line, "](http://"); i >= 0 && strings.Contains(line, base) {
				u := line[i+2:]
				u = u[:strings.Index(u, ")")]
				code, _, _ := publicGet(t, u, nil)
				expectEqual(t, code, http.StatusOK, "rewritten link "+u)
			}
		}

		// importing again gives the same content: unchanged
		out, _, text = env.mcp(alice.Token, "note_import", map[string]any{"project": "vault", "notes": notes, "rewriteAttachments": true})
		expectEqual(t, asInt(out["unchanged"]), 1, "second import: "+text)
	})

	t.Run("without the flag the notes are stored as they are", func(t *testing.T) {
		raw := "![[diagram.png]]"
		_, _, _ = env.mcp(alice.Token, "note_import", map[string]any{"project": "vault", "notes": []any{map[string]any{"path": "raw.md", "content": raw}}})
		read, _, _ := env.mcp(alice.Token, "note_read", map[string]any{"path": "raw.md", "project": "vault"})
		expectEqual(t, fmt.Sprint(read["content"]), raw, "raw content")
	})

	t.Run("private attachments are never linked", func(t *testing.T) {
		env.mcp(alice.Token, "note_attachment_import", map[string]any{"project": "private-vault", "files": []any{map[string]any{"path": "secret.png", "contentBase64": b64("SECRET")}}})
		out, _, text := env.mcp(alice.Token, "note_import", map[string]any{"project": "private-vault", "rewriteAttachments": true,
			"notes": []any{map[string]any{"path": "a.md", "content": "![[secret.png]]"}}})
		expectEqual(t, asInt(out["attachmentsRewritten"]), 0, "rewritten: "+text)
		expect(t, out["attachmentsWarning"] != nil, "a warning is expected: %s", text)
	})

	t.Run("users can't use the attachments of each other", func(t *testing.T) {
		out, _, text := env.mcp(bob.Token, "note_import", map[string]any{"project": "vault", "rewriteAttachments": true,
			"notes": []any{map[string]any{"path": "b.md", "content": "![[diagram.png]]"}}})
		expectEqual(t, asInt(out["attachmentsRewritten"]), 0, "bob must not link alice's files: "+text)
		read, _, _ := env.mcp(bob.Token, "note_read", map[string]any{"path": "b.md", "project": "vault"})
		expectEqual(t, fmt.Sprint(read["content"]), "![[diagram.png]]", "bob's note")
		// bob's attachments of the same project name are his own
		bout, _, text := env.mcp(bob.Token, "note_attachment_import", map[string]any{"project": "vault", "public": true,
			"files": []any{map[string]any{"path": "assets/diagram.png", "contentBase64": b64("BOB")}}})
		bu := fmt.Sprint(attachmentResults(t, bout)["assets/diagram.png"]["url"])
		expect(t, bu != diagramURL, "same url for two users: %s", text)
		_, body, _ := publicGet(t, bu, nil)
		expectEqual(t, body, "BOB", "bob's public file")
		_, body, _ = publicGet(t, diagramURL, nil)
		expectEqual(t, body, "PNG-DATA-NEW", "alice's public file is untouched")
	})

	t.Run("the HTTP API", func(t *testing.T) {
		res := env.do(http.MethodPost, "/api/notes/attachments", alice.Token, map[string]any{"project": "http-vault", "public": true,
			"files": []any{map[string]any{"path": "pic.png", "contentBase64": b64("HTTP-PIC")}}})
		expectStatus(t, res, http.StatusOK)
		expectEqual(t, len(res.list("results")), 1, "results")
		expectStatus(t, env.do(http.MethodPost, "/api/notes/attachments", "", map[string]any{"files": []any{}}), http.StatusUnauthorized)
		expectStatus(t, env.do(http.MethodPost, "/api/notes/attachments", alice.Token, map[string]any{"files": []any{}}), http.StatusBadRequest)
		expectStatus(t, env.do(http.MethodPost, "/api/notes/attachments", alice.Token, map[string]any{"project": "a/b", "files": files[:1]}), http.StatusBadRequest)
	})

	t.Run("limits", func(t *testing.T) {
		many := make([]any, 41)
		for i := range many {
			many[i] = map[string]any{"path": fmt.Sprintf("f%d.png", i), "contentBase64": b64("x")}
		}
		_, isErr, _ := env.mcp(alice.Token, "note_attachment_import", map[string]any{"files": many})
		expect(t, isErr, "41 files must be refused")
		big := base64.StdEncoding.EncodeToString(make([]byte, 21<<20))
		out, isErr, text := env.mcp(alice.Token, "note_attachment_import", map[string]any{"project": "big", "files": []any{map[string]any{"path": "big.bin", "contentBase64": big}}})
		expect(t, !isErr, "the call itself succeeds: %s", text)
		expectEqual(t, fmt.Sprint(attachmentResults(t, out)["big.bin"]["status"]), "failed", "file over 20MB")
	})
}
