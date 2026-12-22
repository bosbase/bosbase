package apis

import (
	"fmt"
	"slices"
	"strings"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
)

// The memory index: one line (title and description) for every memory which has a
// description. It is given to the AI at the start of every session, the AI picks the
// memories relevant to its task and reads them with memory_get. Matching by meaning is
// done by the AI itself, so no embeddings are needed.

const (
	mcpIndexMaxEntries      = 200
	mcpIndexMaxChars        = 8000
	mcpDescriptionMaxLength = 200
)

// mcpIndexKindOrder is the order of the kinds in the index.
var mcpIndexKindOrder = []string{"instruction", "persona", "fact", "episodic"}

// mcpNotSuperseded filters out the memories replaced by a newer one.
const mcpNotSuperseded = "COALESCE([[metadata]]->>'supersededBy', '') = ''"

// mcpMarkSuperseded records that the memories of owner were replaced by the memory id.
// They stay readable by id and listed by memory_list, but are no longer recalled.
func mcpMarkSuperseded(app core.App, owner, id string, oldIds []string) error {
	for _, old := range oldIds {
		res, err := app.DB().NewQuery(fmt.Sprintf(
			`UPDATE {{%s}} SET [[metadata]] = [[metadata]] || jsonb_build_object('supersededBy', {:by}::text, 'supersededAt', NOW())
			WHERE [[id]] = {:id} AND [[owner]] = {:owner}`, mcpMemoriesTable,
		)).Bind(dbx.Params{"by": id, "id": old, "owner": owner}).Execute()
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return mcpToolErr("Memory " + old + " can't be superseded: it was not found among your memories.")
		}
	}
	return nil
}

// mcpCleanDescription makes a description fit on one line of the index.
func mcpCleanDescription(s string) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > mcpDescriptionMaxLength {
		return string(r[:mcpDescriptionMaxLength-1]) + "…"
	}
	return string(r)
}

// mcpSetDescription sets or, when empty, removes the description of a memory.
func mcpSetDescription(metadata map[string]any, description string) map[string]any {
	out := map[string]any{}
	for k, v := range metadata {
		out[k] = v
	}
	if d := mcpCleanDescription(description); d != "" {
		out["description"] = d
	} else {
		delete(out, "description")
	}
	return out
}

// mcpMemoryIndex returns the index lines of the private memories of owner (of the
// project and the default project when namespace is set) and the number left out.
func mcpMemoryIndex(app core.App, owner, namespace string) ([]string, int, error) {
	if owner == "" {
		return nil, 0, nil
	}
	params := dbx.Params{}
	filter := "COALESCE([[metadata]]->>'description', '') <> ''"
	// the superseded memories are left out by mcpLoadContextRows
	if namespace != "" {
		params["indexNs"] = namespace
		params["indexDefault"] = mcpDefaultNamespace
		filter += " AND [[namespace]] IN ({:indexNs}, {:indexDefault})"
	}
	rows, err := mcpLoadContextRows(app, owner, filter, params, "[[updated]] DESC", mcpIndexMaxEntries+1)
	if err != nil {
		return nil, 0, err
	}

	lines := []string{}
	kinds := []int{}
	size := 0
	for _, r := range rows {
		description, _ := r.metadata()["description"].(string)
		line := fmt.Sprintf("- %s | %s: %s", r.Id, mcpTruncate(strings.Join(strings.Fields(r.Title), " "), 80), description)
		kind := r.kind()
		if kind == "" {
			kind = "fact"
		}
		date := r.Updated
		if len(date) > 10 {
			date = date[:10]
		}
		line += " (" + kind + ", " + date + ")"
		if r.Namespace != mcpDefaultNamespace {
			line += " [" + r.Namespace + "]"
		}
		if len(lines) == mcpIndexMaxEntries || size+len(line) > mcpIndexMaxChars {
			break
		}
		lines = append(lines, line)
		kinds = append(kinds, slices.Index(mcpIndexKindOrder, kind))
		size += len(line) + 1
	}

	omitted := len(rows) - len(lines)

	// the most recent ones are selected above, then grouped by kind to be easy to scan
	order := make([]int, len(lines))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return kinds[a] - kinds[b] })
	sorted := make([]string, len(lines))
	for i, n := range order {
		sorted[i] = lines[n]
	}

	return sorted, omitted, nil
}
