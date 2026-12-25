package apis

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
	"net/url"
	"path"
	"regexp"
	"strings"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/s3gateway"
)

// Attachments of a knowledge vault (images, PDFs... of an Obsidian vault).
//
// note_attachment_import stores the files in the file storage of the caller (the built-in S3 server by default)
// under notes/<project>/<vault relative path>, so they stay private to the user, and optionally makes them public.
// note_import with rewriteAttachments then turns the Obsidian embeds (![[image.png]]) and the relative markdown
// images into links to the public files, so the notes display their attachments from anywhere.

const (
	mcpMaxAttachmentFiles     = 40
	mcpMaxAttachmentBytes     = 20 << 20
	mcpMaxAttachmentTotalSize = 24 << 20

	attachmentKind = "note-attachment"
)

var mcpNoteAttachmentTools []mcpTool

func init() {
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	fileItem := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path":          str("Vault relative path of the attachment, eg. \"assets/diagram.png\"."),
			"contentBase64": str("Base64 encoded file content."),
			"contentType":   str("MIME type (detected from the extension when empty)."),
		},
		"required": []string{"path", "contentBase64"},
	}
	mcpNoteAttachmentTools = []mcpTool{{
		Name: "note_attachment_import",
		Description: "Import the attachments (images, PDFs, audio...) of an Obsidian vault into the file storage, next to the notes of a project (up to 40 files and 24MB per call: call it again for the next batch; larger files: storage_presign_upload). " +
			"Keep the vault relative paths. Skip the .obsidian folder and the .md notes (use note_import for them). Re-importing is safe: unchanged files are reported as unchanged. " +
			"Set public: true to make the attachments readable by anybody with the link (read-only, CDN style): this is what lets the notes show their images from anywhere. " +
			"Then call note_import with rewriteAttachments: true so ![[image.png]] and ![](assets/image.png) point to the public URLs.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"project":  str("Vault/project name. Defaults to \"default\"."),
				"files":    map[string]any{"type": "array", "items": fileItem, "description": "The attachments to store."},
				"public":   map[string]any{"type": "boolean", "description": "Make the attachments of the project public (read-only, no login needed). Default false."},
				"provider": str("Storage provider id or name (the default provider when empty). Only the built-in S3 server supports public."),
			},
			"required": []string{"files"},
		},
		Handler: mcpNoteAttachmentImport,
	}}
}

func attachmentProjectOK(project string) bool {
	if project == "" || len(project) > 100 || project == "." || project == ".." {
		return false
	}
	return !strings.ContainsAny(project, "/\\*?\"") && !strings.ContainsRune(project, 0)
}

// attachmentPath normalizes the vault relative path of an attachment.
func attachmentPath(p string) (string, error) {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	p = strings.TrimPrefix(path.Clean("/"+p), "/")
	if p == "" || p == "." || strings.HasPrefix(p, "..") {
		return "", fmt.Errorf("invalid path.")
	}
	if len(p) > 512 {
		return "", fmt.Errorf("path is too long (max 512 characters).")
	}
	if err := s3gateway.ValidatePrefix(p); err != nil {
		return "", err
	}
	return p, nil
}

func attachmentEscapeKey(key string) string {
	parts := strings.Split(key, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

func mcpNoteAttachmentImport(e *core.RequestEvent, args json.RawMessage) (any, error) {
	payload := struct {
		Namespace string `json:"namespace"`
		Files     []struct {
			Path          string `json:"path"`
			ContentBase64 string `json:"contentBase64"`
			ContentType   string `json:"contentType"`
		} `json:"files"`
		Public   bool   `json:"public"`
		Provider string `json:"provider"`
	}{}
	if err := mcpBindArgs(args, &payload); err != nil {
		return nil, err
	}
	project := strings.TrimSpace(payload.Namespace)
	if project == "" {
		project = mcpDefaultNamespace
	}
	if !attachmentProjectOK(project) {
		return nil, mcpToolErr("The project name can't contain / \\ * ? or \" characters.")
	}
	if len(payload.Files) == 0 {
		return nil, mcpToolErr("files is required (a non empty array).")
	}
	if len(payload.Files) > mcpMaxAttachmentFiles {
		return nil, mcpToolErr(fmt.Sprintf("Too many files in one call (max %d): split the import in several calls.", mcpMaxAttachmentFiles))
	}

	total := 0
	for _, f := range payload.Files {
		total += base64.StdEncoding.DecodedLen(len(f.ContentBase64))
	}
	if total > mcpMaxAttachmentTotalSize {
		return nil, mcpToolErr("The files are too large for one call (max 24MB): split the import in several calls.")
	}

	counts := map[string]int{"created": 0, "updated": 0, "unchanged": 0, "skipped": 0, "failed": 0}
	results := make([]map[string]any, len(payload.Files))
	seen := map[string]struct{}{}
	folderKey, folderBucket, folderProvider := "", "", ""
	publicOK := payload.Public

	finish := func(i int, res map[string]any) {
		results[i] = res
		counts[res["status"].(string)]++
	}

	for i, f := range payload.Files {
		rel, err := attachmentPath(f.Path)
		if err != nil {
			finish(i, map[string]any{"path": f.Path, "status": "failed", "error": err.Error()})
			continue
		}
		lower := strings.ToLower(rel)
		first := strings.SplitN(lower, "/", 2)[0]
		switch {
		case first == ".obsidian" || first == ".trash" || first == ".git":
			finish(i, map[string]any{"path": rel, "status": "skipped", "reason": "vault configuration is not imported."})
			continue
		case strings.HasSuffix(lower, ".md"):
			finish(i, map[string]any{"path": rel, "status": "skipped", "reason": "markdown notes are imported with note_import."})
			continue
		}
		if _, dup := seen[lower]; dup {
			finish(i, map[string]any{"path": rel, "status": "failed", "error": "duplicate path in the batch."})
			continue
		}
		seen[lower] = struct{}{}

		content, err := base64.StdEncoding.DecodeString(f.ContentBase64)
		if err != nil || len(content) == 0 {
			finish(i, map[string]any{"path": rel, "status": "failed", "error": "contentBase64 must be valid base64 and not empty."})
			continue
		}
		if len(content) > mcpMaxAttachmentBytes {
			finish(i, map[string]any{"path": rel, "status": "failed", "error": "the file is larger than 20MB: upload it with storage_presign_upload."})
			continue
		}
		sum := sha256.Sum256(content)
		hash := hex.EncodeToString(sum[:])
		contentType := strings.TrimSpace(f.ContentType)
		if contentType == "" {
			contentType = mime.TypeByExtension(path.Ext(rel))
		}
		metadata := map[string]any{"kind": attachmentKind, "project": project, "path": rel, "sha256": hash}

		// the same file already imported?
		existing := struct {
			Id     string `db:"id"`
			Hash   string `db:"hash"`
			Bucket string `db:"bucket"`
			Key    string `db:"key"`
		}{}
		err = e.App.DB().NewQuery(`
			SELECT [[id]], COALESCE([[metadata]]->>'sha256', '') AS [[hash]], [[bucket]], [[key]]
			FROM {{_storage_objects}}
			WHERE [[owner]] = {:owner} AND [[status]] = 'uploaded'
			  AND [[metadata]]->>'kind' = {:kind} AND [[metadata]]->>'project' = {:project} AND [[metadata]]->>'path' = {:path}
			ORDER BY [[created]] DESC LIMIT 1`).Bind(dbx.Params{
			"owner": e.Auth.Id, "kind": attachmentKind, "project": project, "path": rel,
		}).One(&existing)
		hasExisting := err == nil && existing.Id != ""

		var obj map[string]any
		status := "created"
		switch {
		case hasExisting && existing.Hash == hash:
			status = "unchanged"
			obj = map[string]any{"id": existing.Id, "bucket": existing.Bucket, "key": existing.Key, "providerName": s3gateway.ProviderName}
			// the provider name matters for public access only
			var pn string
			if e.App.DB().NewQuery("SELECT [[providerName]] FROM {{_storage_objects}} WHERE [[id]] = {:id}").Bind(dbx.Params{"id": existing.Id}).Row(&pn) == nil {
				obj["providerName"] = pn
			}
		case hasExisting:
			status = "updated"
			res, err := mcpDispatchJSON(e, "PUT", "/api/storage/objects/"+existing.Id, nil, map[string]any{
				"contentBase64": f.ContentBase64, "contentType": contentType, "metadata": metadata,
			})
			if err != nil {
				finish(i, map[string]any{"path": rel, "status": "failed", "error": mcpErrText(err)})
				continue
			}
			obj, _ = res.(map[string]any)
		default:
			body := map[string]any{
				"filename": path.Base(rel), "contentBase64": f.ContentBase64, "contentType": contentType,
				"key": "notes/" + project + "/" + rel, "metadata": metadata,
			}
			if payload.Provider != "" {
				body["provider"] = payload.Provider
			}
			res, err := mcpDispatchJSON(e, "POST", "/api/storage/objects", nil, body)
			if err != nil {
				finish(i, map[string]any{"path": rel, "status": "failed", "error": mcpErrText(err)})
				continue
			}
			obj, _ = res.(map[string]any)
		}

		key, _ := obj["key"].(string)
		bucket, _ := obj["bucket"].(string)
		provider, _ := obj["providerName"].(string)
		if folderKey == "" && strings.HasSuffix(key, "/"+rel) {
			folderKey = strings.TrimSuffix(key, rel)
			folderBucket, folderProvider = bucket, provider
		}
		finish(i, map[string]any{"path": rel, "status": status, "id": obj["id"], "key": key, "size": len(content)})
	}

	out := map[string]any{
		"project":   project,
		"total":     len(payload.Files),
		"created":   counts["created"],
		"updated":   counts["updated"],
		"unchanged": counts["unchanged"],
		"skipped":   counts["skipped"],
		"failed":    counts["failed"],
		"results":   results,
	}

	if payload.Public && folderKey != "" {
		if !strings.EqualFold(folderProvider, s3gateway.ProviderName) {
			out["publicError"] = "Only the files stored on the built-in S3 server can be made public."
			publicOK = false
		} else {
			rule, err := mcpDispatchJSON(e, "POST", "/api/s3/public", nil, map[string]any{"bucket": folderBucket, "prefix": folderKey})
			if err != nil {
				out["publicError"] = mcpErrText(err)
				publicOK = false
			} else if m, ok := rule.(map[string]any); ok {
				out["public"] = true
				out["folderUrl"] = m["url"]
				out["ruleId"] = m["id"]
			}
		}
	}
	if publicOK && out["public"] == true {
		if st := s3gateway.CurrentStatus(); st != nil {
			for _, r := range results {
				if k, _ := r["key"].(string); k != "" && (r["status"] == "created" || r["status"] == "updated" || r["status"] == "unchanged") {
					r["url"] = strings.TrimRight(st.PublicURL, "/") + "/" + folderBucket + "/" + attachmentEscapeKey(k)
				}
			}
		}
		out["hint"] = "The attachments are public. Import the notes with note_import and rewriteAttachments: true so the embeds point to these URLs."
	} else if !payload.Public {
		out["hint"] = "The attachments are private. Pass public: true to let the notes display them from anywhere, or read them with storage_objects."
	}
	return out, nil
}

func mcpErrText(err error) string {
	if te, ok := err.(*mcpToolError); ok {
		return te.Error()
	}
	return err.Error()
}

// -------------------------------------------------------------------
// Link rewriting
// -------------------------------------------------------------------

type attachmentIndex struct {
	byPath map[string]string
	byName map[string]string // empty value: ambiguous name
}

func (a *attachmentIndex) empty() bool { return a == nil || len(a.byPath) == 0 }

// loadAttachmentIndex returns the public attachments of a project (private ones can't be linked).
func loadAttachmentIndex(e *core.RequestEvent, project string) (*attachmentIndex, error) {
	idx := &attachmentIndex{byPath: map[string]string{}, byName: map[string]string{}}
	st := s3gateway.CurrentStatus()
	if st == nil {
		return idx, nil
	}
	rows := []struct {
		Bucket string `db:"bucket"`
		Key    string `db:"key"`
		Path   string `db:"path"`
	}{}
	if err := e.App.DB().NewQuery(`
		SELECT [[bucket]], [[key]], [[metadata]]->>'path' AS [[path]]
		FROM {{_storage_objects}}
		WHERE [[owner]] = {:owner} AND [[status]] = 'uploaded' AND LOWER([[providerName]]) = LOWER({:provider})
		  AND [[metadata]]->>'kind' = {:kind} AND [[metadata]]->>'project' = {:project}`).Bind(dbx.Params{
		"owner": e.Auth.Id, "provider": s3gateway.ProviderName, "kind": attachmentKind, "project": project,
	}).All(&rows); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return idx, nil
	}
	rules, err := s3gateway.NewStore(e.App).PublicRules(e.Auth.Id, false)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		public := false
		for _, rule := range rules {
			if rule.Bucket != r.Bucket {
				continue
			}
			if rule.Prefix == "" || rule.Prefix == r.Key || (strings.HasSuffix(rule.Prefix, "/") && strings.HasPrefix(r.Key, rule.Prefix)) {
				public = true
				break
			}
		}
		if !public || r.Path == "" {
			continue
		}
		link := strings.TrimRight(st.PublicURL, "/") + "/" + r.Bucket + "/" + attachmentEscapeKey(r.Key)
		lp := strings.ToLower(r.Path)
		idx.byPath[lp] = link
		name := path.Base(lp)
		if _, dup := idx.byName[name]; dup {
			idx.byName[name] = ""
		} else {
			idx.byName[name] = link
		}
	}
	return idx, nil
}

var (
	reWikiLink = regexp.MustCompile(`(!?)\[\[([^\]|#]+)(?:#[^\]|]*)?(?:\|([^\]]*))?\]\]`)
	reMdLink   = regexp.MustCompile(`(!?)\[([^\]]*)\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
	reSizeOnly = regexp.MustCompile(`^\d+(x\d+)?$`)
)

var imageExts = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".svg": true, ".bmp": true, ".avif": true}

// rewriteAttachments replaces the references to the imported attachments by links to the public files.
// It returns the new content, the number of replaced references and the references that were not resolved.
func (a *attachmentIndex) rewrite(content, notePath string) (string, int, []string) {
	count := 0
	var unresolved []string
	lines := strings.Split(content, "\n")
	inFence := false
	fence := ""

	resolve := func(target, base string) (string, bool) {
		t := strings.ToLower(strings.TrimSpace(target))
		t = strings.TrimPrefix(t, "./")
		if t == "" {
			return "", false
		}
		if base != "" {
			if u, ok := a.byPath[path.Clean(path.Join(base, t))]; ok {
				return u, true
			}
		}
		if u, ok := a.byPath[strings.TrimPrefix(path.Clean("/"+t), "/")]; ok {
			return u, true
		}
		if u := a.byName[path.Base(t)]; u != "" {
			return u, true
		}
		return "", false
	}
	isAttachmentRef := func(target string) bool {
		ext := strings.ToLower(path.Ext(target))
		return ext != "" && ext != ".md" && len(ext) <= 6 && !strings.ContainsAny(ext, " ")
	}

	noteDir := strings.ToLower(path.Dir(notePath))
	if noteDir == "." {
		noteDir = ""
	}

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			marker := trimmed[:3]
			if !inFence {
				inFence, fence = true, marker
			} else if marker == fence {
				inFence = false
			}
			continue
		}
		if inFence {
			continue
		}

		line = replaceOutsideCode(line, reWikiLink, func(m string) string {
			sub := reWikiLink.FindStringSubmatch(m)
			embed, target, alias := sub[1] == "!", strings.TrimSpace(sub[2]), sub[3]
			if !isAttachmentRef(target) {
				return m
			}
			u, ok := resolve(target, noteDir)
			if !ok {
				unresolved = append(unresolved, target)
				return m
			}
			count++
			name := path.Base(target)
			if embed && imageExts[strings.ToLower(path.Ext(target))] {
				alt := name
				if alias != "" && !reSizeOnly.MatchString(strings.TrimSpace(alias)) {
					alt = alias
				}
				return "![" + alt + "](" + u + ")"
			}
			text := name
			if alias != "" && !reSizeOnly.MatchString(strings.TrimSpace(alias)) {
				text = alias
			}
			return "[" + text + "](" + u + ")"
		})

		line = replaceOutsideCode(line, reMdLink, func(m string) string {
			sub := reMdLink.FindStringSubmatch(m)
			target := sub[3]
			low := strings.ToLower(target)
			if strings.Contains(low, "://") || strings.HasPrefix(low, "#") || strings.HasPrefix(low, "mailto:") || strings.HasPrefix(low, "data:") {
				return m
			}
			decoded, err := url.PathUnescape(target)
			if err != nil {
				decoded = target
			}
			if i := strings.IndexAny(decoded, "#?"); i >= 0 {
				decoded = decoded[:i]
			}
			if !isAttachmentRef(decoded) {
				return m
			}
			u, ok := resolve(decoded, noteDir)
			if !ok {
				unresolved = append(unresolved, decoded)
				return m
			}
			count++
			return sub[1] + "[" + sub[2] + "](" + u + ")"
		})
		lines[i] = line
	}
	return strings.Join(lines, "\n"), count, unresolved
}

// inlineCodeSpans returns the byte ranges of the inline code of a Markdown line: a run of backticks up to the next
// run of the same length.
func inlineCodeSpans(line string) [][2]int {
	run := func(i int) int {
		n := 0
		for i+n < len(line) && line[i+n] == '`' {
			n++
		}
		return n
	}
	var spans [][2]int
	for i := 0; i < len(line); {
		open := run(i)
		if open == 0 {
			i++
			continue
		}
		end := -1
		for j := i + open; j < len(line); {
			n := run(j)
			if n == open {
				end = j + n
				break
			}
			j += max(n, 1)
		}
		if end < 0 {
			i += open // not closed: literal backticks
			continue
		}
		spans = append(spans, [2]int{i, end})
		i = end
	}
	return spans
}

// replaceOutsideCode is re.ReplaceAllStringFunc for the matches that don't start inside inline code.
func replaceOutsideCode(line string, re *regexp.Regexp, replace func(string) string) string {
	spans := inlineCodeSpans(line)
	var b strings.Builder
	last := 0
	for _, m := range re.FindAllStringIndex(line, -1) {
		inCode := false
		for _, s := range spans {
			inCode = inCode || (m[0] >= s[0] && m[0] < s[1])
		}
		if inCode {
			continue
		}
		b.WriteString(line[last:m[0]])
		b.WriteString(replace(line[m[0]:m[1]]))
		last = m[1]
	}
	b.WriteString(line[last:])
	return b.String()
}
