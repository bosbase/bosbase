package apis

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
)

// Working together in shared memory spaces: who may replace a memory, disputes and the
// team memory listed at the start of every session.

const (
	mcpTeamIndexMaxEntries = 60
	mcpTeamIndexMaxChars   = 4000
	mcpDisputeRelation     = "contradicts"
)

// mcpSupersede applies the "supersedes" argument of a new memory. The memories the actor
// may modify are replaced. In a shared space a member can't replace the memory of another
// one: both stay and the old one is marked as disputed (returned ids).
func mcpSupersede(app core.App, scope *mcpScope, id string, oldIds []string) ([]string, error) {
	disputed := []string{}
	for _, old := range oldIds {
		rows, err := mcpLoadMemories(app, []string{old}, []string{scope.writeOwner})
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return nil, mcpToolErr("Memory " + old + " can't be superseded: it was not found among your memories.")
		}
		relation := "supersedes"
		if scope.canModify(rows[0], true) {
			if err := mcpMarkSuperseded(app, scope.writeOwner, id, []string{old}); err != nil {
				return nil, err
			}
			// a replaced memory is no longer disputed
			if _, err := app.DB().Delete(mcpEdgesTable, dbx.HashExp{"owner": scope.writeOwner, "target": old, "relation": mcpDisputeRelation}).Execute(); err != nil {
				return nil, err
			}
		} else {
			relation = mcpDisputeRelation
			disputed = append(disputed, old)
		}
		if _, err := mcpUpsertEdge(app, scope, id, old, relation, 1, nil); err != nil {
			return nil, err
		}
	}
	return disputed, nil
}

// mcpDisputes returns, for the shared memories among ids, the current memories of the same
// space which contradict them.
func mcpDisputes(app core.App, ids []string) map[string][]map[string]any {
	result := map[string][]map[string]any{}
	if len(ids) == 0 {
		return result
	}
	params := dbx.Params{"relation": mcpDisputeRelation, "spaces": mcpSpaceOwnerPrefix + "%"}
	placeholders := make([]string, len(ids))
	for i, id := range ids {
		key := "d" + strconv.Itoa(i)
		params[key] = id
		placeholders[i] = "{:" + key + "}"
	}
	rows := []struct {
		Target string `db:"target"`
		Id     string `db:"id"`
		Title  string `db:"title"`
		Author string `db:"author"`
	}{}
	err := app.DB().NewQuery(fmt.Sprintf(`
		SELECT e.[[target]], m.[[id]], m.[[title]], m.[[author]] FROM {{%s}} e
		JOIN {{%s}} m ON m.[[id]] = e.[[source]] AND m.[[owner]] = e.[[owner]]
		WHERE e.[[relation]] = {:relation} AND e.[[owner]] LIKE {:spaces} AND e.[[target]] IN (%s)
		AND COALESCE(m.[[metadata]]->>'supersededBy', '') = ''
		ORDER BY e.[[created]] LIMIT 200`, mcpEdgesTable, mcpMemoriesTable, strings.Join(placeholders, ","),
	)).Bind(params).All(&rows)
	if err != nil {
		app.Logger().Warn("Failed to load the disputed memories", "error", err)
		return result
	}
	authors := make([]string, len(rows))
	for i, r := range rows {
		authors[i] = r.Author
	}
	names := mcpAuthorNames(app, authors)
	for _, r := range rows {
		result[r.Target] = append(result[r.Target], map[string]any{"id": r.Id, "title": r.Title, "authorName": names[r.Author]})
	}
	return result
}

// mcpAnnotateDisputes adds "disputedBy" to the contradicted shared memories of a result.
func mcpAnnotateDisputes(app core.App, items []map[string]any) {
	ids := []string{}
	for _, item := range items {
		if space, _ := item["space"].(string); space != "" {
			if id, _ := item["id"].(string); id != "" {
				ids = append(ids, id)
			}
		}
	}
	disputes := mcpDisputes(app, ids)
	for _, item := range items {
		id, _ := item["id"].(string)
		if d := disputes[id]; len(d) > 0 {
			item["disputedBy"] = d
		}
	}
}

// mcpTeamIndex returns one line for every memory of the spaces (owner keys), the most
// recently changed first, and whether some were left out. All projects are listed: the
// members rarely name a project the same way.
func mcpTeamIndex(app core.App, spaceKeys []string) ([]string, bool, error) {
	if len(spaceKeys) == 0 {
		return nil, false, nil
	}
	params := dbx.Params{"limit": mcpTeamIndexMaxEntries + 1}
	hidden := []string{}
	for i, tag := range []string{mcpSessionTag, mcpPersonaTag} {
		key := "hidden" + strconv.Itoa(i)
		raw, _ := json.Marshal([]string{tag})
		params[key] = string(raw)
		hidden = append(hidden, "NOT [[tags]] @> {:"+key+"}::jsonb")
	}
	rows := []*mcpMemoryRow{}
	err := app.DB().NewQuery(fmt.Sprintf(
		`SELECT %s FROM {{%s}} WHERE %s AND %s AND %s AND ([[path]] = '' OR COALESCE([[metadata]]->>'description', '') <> '')
		ORDER BY [[updated]] DESC LIMIT {:limit}`,
		mcpMemoryColumns, mcpMemoriesTable, mcpOwnerParams(spaceKeys, params), mcpNotSuperseded, strings.Join(hidden, " AND "),
	)).Bind(params).All(&rows)
	if err != nil {
		return nil, false, err
	}

	ids, authors, spaceIds := []string{}, []string{}, []string{}
	for _, r := range rows {
		ids = append(ids, r.Id)
		authors = append(authors, r.Author)
	}
	for _, key := range spaceKeys {
		spaceIds = append(spaceIds, mcpSpaceIdFromOwner(key))
	}
	spaces := []*mcpSpaceRow{}
	if err := app.DB().Select("id", "name").From(mcpSpacesTable).Where(dbx.In("id", toAnySlice(spaceIds)...)).All(&spaces); err != nil {
		return nil, false, err
	}
	spaceNames := map[string]string{}
	for _, s := range spaces {
		spaceNames[s.Id] = s.Name
	}
	names := mcpAuthorNames(app, authors)
	disputes := mcpDisputes(app, ids)

	lines := []string{}
	size := 0
	for _, r := range rows {
		line := mcpTeamLine(r, spaceNames[mcpSpaceIdFromOwner(r.Owner)], names[r.Author], disputes[r.Id])
		if len(lines) == mcpTeamIndexMaxEntries || size+len(line) > mcpTeamIndexMaxChars {
			break
		}
		lines = append(lines, line)
		size += len(line) + 1
	}
	return lines, len(rows) > len(lines), nil
}

// mcpTeamLine is the line of a shared memory in the team index.
func mcpTeamLine(r *mcpMemoryRow, space, author string, disputes []map[string]any) string {
	oneLine := func(s string, max int) string { return mcpTruncate(strings.Join(strings.Fields(s), " "), max) }
	summary, _ := r.metadata()["description"].(string)
	if summary == "" {
		summary = oneLine(r.Content, 120)
	}
	updated := r.Updated
	if len(updated) > 16 {
		updated = updated[:16]
	}
	line := fmt.Sprintf("- %s | %s: %s (space %s", r.Id, oneLine(r.Title, 80), oneLine(summary, mcpDescriptionMaxLength), space)
	if author != "" {
		line += ", by " + oneLine(author, 60)
	}
	line += ", " + updated + ")"
	if r.Namespace != mcpDefaultNamespace {
		line += " [" + r.Namespace + "]"
	}
	for _, d := range disputes {
		id, _ := d["id"].(string)
		line += " DISPUTED by " + id
	}
	return line
}
