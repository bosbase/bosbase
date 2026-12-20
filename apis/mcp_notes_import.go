package apis

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/tools/router"
	"github.com/spf13/cast"
)

// Bulk import of notes (eg. a whole Obsidian vault) and the HTTP API of the
// knowledge vault.
//
// Every note is saved through the same pipeline as note_write, so the
// frontmatter properties, #tags, [[wikilinks]] (including the links to notes
// imported later in the same or in another batch), versions and embeddings
// are handled identically. The notes are always saved under the caller's own
// scope, so the data of the users stays isolated.

const (
	mcpMaxImportNotes = 200
	mcpMaxImportBytes = 16 << 20
)

var mcpNoteImportTools []mcpTool

func init() {
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	strArr := func(desc string) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
	}

	noteItem := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path":     str("Vault relative note path, eg. \"projects/bosbase.md\" (the .md extension is optional)."),
			"content":  str("Markdown content, including the YAML frontmatter."),
			"title":    str("Optional title (defaults to the frontmatter title, the first # heading or the file name)."),
			"tags":     strArr("Extra tags (inline #tags and frontmatter tags are detected automatically)."),
			"metadata": map[string]any{"type": "object", "description": "Optional hidden JSON metadata."},
		},
		"required": []string{"path", "content"},
	}

	mcpNoteImportTools = []mcpTool{
		{
			Name: "note_import",
			Description: "Bulk import markdown notes into a knowledge base, eg. to move a whole Obsidian vault into BosBase (up to 200 notes / 16MB per call: call it again for the next batch). " +
				"Keep the vault relative paths so the folders and the [[wikilinks]] keep working; links are resolved whatever the order of the notes and across batches. " +
				"Skip the .obsidian folder and the non markdown files (import the attachments first with note_attachment_import, then pass rewriteAttachments: true here). Re-importing is safe: unchanged notes are reported as unchanged. " +
				"A failing note never aborts the batch: check the per note status in the result.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project": str("Vault/project name. Defaults to \"default\"."),
					"notes":   map[string]any{"type": "array", "items": noteItem, "description": "The notes to save."},
					"rewriteAttachments": map[string]any{
						"type":        "boolean",
						"description": "Replace the references to the attachments imported with note_attachment_import (public: true) of the same project (![[image.png]], ![](assets/image.png), [[doc.pdf]]) by links to the public files. Default false: the notes are stored as they are.",
					},
					"onConflict": map[string]any{
						"type":        "string",
						"enum":        []string{"overwrite", "skip"},
						"description": "What to do when a note with the same path exists: overwrite (default, the previous content is kept in the version history) or skip.",
					},
				},
				"required": []string{"notes"},
			},
			Handler: mcpNoteImport,
		},
	}
}

type mcpImportNote struct {
	Path     string         `json:"path"`
	Content  *string        `json:"content"`
	Title    *string        `json:"title"`
	Tags     *[]string      `json:"tags"`
	Metadata map[string]any `json:"metadata"`
}

func mcpNoteImport(e *core.RequestEvent, args json.RawMessage) (any, error) {
	scope, err := mcpResolveScope(e, args)
	if err != nil {
		return nil, err
	}

	payload := struct {
		Namespace  string          `json:"namespace"`
		Notes      []mcpImportNote `json:"notes"`
		OnConflict string          `json:"onConflict"`
		// RewriteAttachments turns the references to the public attachments of the project into links
		RewriteAttachments bool `json:"rewriteAttachments"`
	}{}
	if err := mcpBindArgs(args, &payload); err != nil {
		return nil, err
	}

	if len(payload.Notes) == 0 {
		return nil, mcpToolErr("notes is required (a non empty array).")
	}
	if len(payload.Notes) > mcpMaxImportNotes {
		return nil, mcpToolErr("Too many notes in one call (max " + cast.ToString(mcpMaxImportNotes) + "): split the import in several calls.")
	}

	skipExisting := false
	switch strings.ToLower(strings.TrimSpace(payload.OnConflict)) {
	case "", "overwrite":
	case "skip":
		skipExisting = true
	default:
		return nil, mcpToolErr("onConflict must be overwrite or skip.")
	}

	namespace := strings.TrimSpace(payload.Namespace)
	if namespace == "" {
		namespace = mcpDefaultNamespace
	}

	var attachments *attachmentIndex
	rewritten := make([]int, len(payload.Notes))
	unresolvedSet := map[string]struct{}{}
	if payload.RewriteAttachments {
		idx, err := loadAttachmentIndex(e, namespace)
		if err != nil {
			return nil, err
		}
		attachments = idx
		if idx.empty() {
			unresolvedSet = nil
		}
		for i := range payload.Notes {
			n := &payload.Notes[i]
			if n.Content == nil || idx.empty() {
				continue
			}
			notePath, err := mcpNormalizeNotePath(n.Path)
			if err != nil {
				continue
			}
			content, count, unresolved := idx.rewrite(*n.Content, notePath)
			rewritten[i] = count
			if count > 0 {
				n.Content = &content
			}
			for _, u := range unresolved {
				if len(unresolvedSet) < 50 {
					unresolvedSet[u] = struct{}{}
				}
			}
		}
	}

	totalBytes := 0
	for _, n := range payload.Notes {
		if n.Content != nil {
			totalBytes += len(*n.Content)
		}
	}
	if totalBytes > mcpMaxImportBytes {
		return nil, mcpToolErr("The notes are too large for one call (max 16MB): split the import in several calls.")
	}

	type prepared struct {
		index int
		path  string
		note  *mcpImportNote
		title string
	}

	results := make([]map[string]any, len(payload.Notes))
	counts := map[string]int{"created": 0, "updated": 0, "unchanged": 0, "skipped": 0, "failed": 0}
	fail := func(i int, notePath, msg string) {
		results[i] = map[string]any{"path": notePath, "status": "failed", "error": msg}
		counts["failed"]++
	}

	// validate the notes and compute the text to embed
	seen := map[string]struct{}{}
	valid := []*prepared{}
	for i := range payload.Notes {
		n := &payload.Notes[i]

		notePath, err := mcpNormalizeNotePath(n.Path)
		if err != nil {
			fail(i, n.Path, err.Error())
			continue
		}
		if n.Content == nil {
			fail(i, notePath, "content is required.")
			continue
		}
		if len(strings.TrimSpace(*n.Content)) > mcpMaxContentLength {
			fail(i, notePath, "content is too long (max "+cast.ToString(mcpMaxContentLength)+" bytes).")
			continue
		}
		key := strings.ToLower(notePath)
		if _, ok := seen[key]; ok {
			fail(i, notePath, "duplicate path in the batch.")
			continue
		}
		seen[key] = struct{}{}

		content := strings.TrimSpace(*n.Content)
		title := ""
		switch {
		case n.Title != nil && strings.TrimSpace(*n.Title) != "":
			title = strings.TrimSpace(*n.Title)
		case mcpParseMarkdown(content).Title != "":
			title = mcpParseMarkdown(content).Title
		default:
			title = mcpNoteBaseName(notePath)
		}

		valid = append(valid, &prepared{index: i, path: notePath, note: n, title: title})
	}

	// find the existing notes and keep only the ones to write
	type pending struct {
		*prepared
		current *mcpMemoryRow
	}
	toWrite := []*pending{}
	for _, p := range valid {
		current, err := mcpFindNote(e.App, []string{scope.writeOwner}, &mcpNoteRef{Namespace: namespace, Path: p.path})
		if err != nil {
			if _, ok := err.(*mcpToolError); !ok {
				return nil, err
			}
			current = nil
		}

		if current != nil {
			if skipExisting {
				results[p.index] = map[string]any{"path": p.path, "status": "skipped", "id": current.Id}
				counts["skipped"]++
				continue
			}
			if p.note.Title == nil && p.note.Tags == nil && p.note.Metadata == nil && strings.TrimSpace(*p.note.Content) == current.Content {
				results[p.index] = map[string]any{"path": p.path, "status": "unchanged", "id": current.Id}
				counts["unchanged"]++
				continue
			}
		}

		toWrite = append(toWrite, &pending{prepared: p, current: current})
	}

	// embed the notes to write with a single provider call
	var warning string
	vectors := [][]float64{}
	model := ""
	if len(toWrite) > 0 {
		texts := make([]string, len(toWrite))
		for i, p := range toWrite {
			texts[i] = strings.TrimSpace(p.title + "\n" + strings.TrimSpace(*p.note.Content))
		}
		vecs, target, embedErr := embedTexts(e.Request.Context(), e.App, texts)
		switch {
		case embedErr != nil:
			e.App.Logger().Warn("MCP import embedding failure", "error", embedErr)
			warning = "Embedding failed, the notes are only searchable by keywords until they are re-embedded: " + embedErr.Error()
		case target != nil && len(vecs) == len(texts):
			vectors, model = vecs, target.Model
		}
	}

	for i, p := range toWrite {
		if err := e.Request.Context().Err(); err != nil {
			fail(p.index, p.path, "the request was cancelled before this note was saved.")
			continue
		}

		in := &mcpSaveInput{
			Namespace: namespace,
			Path:      &p.path,
			Title:     p.note.Title,
			Content:   p.note.Content,
			Tags:      p.note.Tags,
			SkipEmbed: len(vectors) == 0,
		}
		if p.note.Metadata != nil {
			in.Metadata = &p.note.Metadata
		}
		if p.current == nil && in.Tags == nil {
			in.Tags = &[]string{}
		}
		if len(vectors) > 0 {
			in.Embedding = vectors[i]
			in.EmbeddingModel = model
		}

		saved, _, err := mcpSaveMemory(e, scope, p.current, in, nil)
		if err != nil {
			if _, ok := err.(*mcpToolError); !ok {
				e.App.Logger().Error("MCP note import failure", "path", p.path, "error", err)
				fail(p.index, p.path, "internal error while saving the note.")
			} else {
				fail(p.index, p.path, err.Error())
			}
			continue
		}

		status := "updated"
		if p.current == nil {
			status = "created"
		}
		counts[status]++
		results[p.index] = map[string]any{
			"path":   saved.Path,
			"status": status,
			"id":     saved.Id,
			"title":  saved.Title,
			"links":  len(saved.links()),
		}
	}

	totalRewritten := 0
	for i, r := range results {
		if rewritten[i] > 0 && r != nil {
			r["attachmentsRewritten"] = rewritten[i]
			totalRewritten += rewritten[i]
		}
	}

	out := map[string]any{
		"project":   namespace,
		"total":     len(payload.Notes),
		"created":   counts["created"],
		"updated":   counts["updated"],
		"unchanged": counts["unchanged"],
		"skipped":   counts["skipped"],
		"failed":    counts["failed"],
		"results":   results,
		"hint": "Links to notes that are not imported yet stay unresolved and are resolved automatically when those notes are saved. " +
			"When the import is complete, use note_graph to check the orphans and knowledge_suggest_links (apply: true) to connect related notes.",
	}
	if warning != "" {
		out["warning"] = warning
	}
	if payload.RewriteAttachments {
		out["attachmentsRewritten"] = totalRewritten
		if attachments.empty() {
			out["attachmentsWarning"] = "No public attachment was found for this project: import them with note_attachment_import and public: true first."
		} else if len(unresolvedSet) > 0 {
			list := make([]string, 0, len(unresolvedSet))
			for u := range unresolvedSet {
				list = append(list, u)
			}
			sort.Strings(list)
			out["unresolvedAttachments"] = list
		}
	}
	return out, nil
}

// -------------------------------------------------------------------
// HTTP API
// -------------------------------------------------------------------

// bindNotesApi exposes the knowledge vault over HTTP with the same behavior
// and permissions as the MCP note tools (the private vault of the authenticated
// user, or a shared space with the "space" argument).
func bindNotesApi(app core.App, rg *router.RouterGroup[*core.RequestEvent]) {
	sub := rg.Group("/notes").Bind(RequireAuth())

	sub.GET("", notesQueryCall(mcpNoteList, "tags"))
	sub.PUT("", notesBodyCall(mcpNoteWrite))
	sub.DELETE("", notesQueryCall(mcpNoteDelete))
	sub.POST("/import", notesBodyCall(mcpNoteImport))
	sub.POST("/attachments", notesBodyCall(mcpNoteAttachmentImport)).Bind(BodyLimit(40 << 20))
	sub.GET("/read", notesQueryCall(mcpNoteRead))
	sub.POST("/move", notesBodyCall(mcpNoteMove))
	sub.GET("/backlinks", notesQueryCall(mcpNoteBacklinks))
	sub.GET("/tags", notesQueryCall(mcpNoteTags))
	sub.GET("/graph", notesQueryCall(mcpNoteGraph))
	sub.GET("/associate", notesQueryCall(mcpKnowledgeAssociate))
	sub.POST("/suggest-links", notesBodyCall(mcpKnowledgeSuggestLinks))
}

func notesBodyCall(handler func(*core.RequestEvent, json.RawMessage) (any, error)) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		args := map[string]any{}
		if err := e.BindBody(&args); err != nil {
			return e.BadRequestError("Failed to read the request body.", err)
		}
		out, err := mcpHTTPCall(e, handler, args)
		if err != nil {
			return err
		}
		return e.JSON(http.StatusOK, out)
	}
}

// notesQueryCall maps the query parameters to the tool arguments
// (numbers and booleans are converted, the listed keys are kept as arrays).
func notesQueryCall(handler func(*core.RequestEvent, json.RawMessage) (any, error), arrayKeys ...string) func(*core.RequestEvent) error {
	arrays := map[string]struct{}{}
	for _, k := range arrayKeys {
		arrays[k] = struct{}{}
	}

	return func(e *core.RequestEvent) error {
		args := map[string]any{}
		for key, values := range e.Request.URL.Query() {
			if len(values) == 0 {
				continue
			}
			if _, ok := arrays[key]; ok {
				args[key] = values
				continue
			}
			v := values[0]
			switch key {
			case "limit", "offset", "depth":
				args[key] = cast.ToInt(v)
			case "recursive", "includeShared", "includeUnlinked", "memories", "semantic":
				args[key] = cast.ToBool(v)
			case "ids":
				args[key] = strings.Split(v, ",")
			default:
				args[key] = v
			}
		}
		// the "q" alias of the search endpoints
		if q, ok := args["q"]; ok {
			args["query"] = q
			delete(args, "q")
		}

		out, err := mcpHTTPCall(e, handler, args)
		if err != nil {
			return err
		}
		return e.JSON(http.StatusOK, out)
	}
}
