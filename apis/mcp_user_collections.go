package apis

import (
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/bosbase/bosbase-enterprise/core"
)

// MCP tool for the private collections of the regular users (see user_collections.go): a thin wrapper around the
// /api/my routes, so the rules are the ones of the HTTP API. The records of a table are read and written with the
// record tools (records_list, record_get, record_create, record_update, record_delete) or api_request.

var mcpUserCollectionTools []mcpTool

func init() {
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	boolean := func(desc string) map[string]any { return map[string]any{"type": "boolean", "description": desc} }
	list := func(desc string) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": desc}
	}
	actions := func(l ...string) map[string]any { return map[string]any{"type": "string", "enum": l} }

	mcpUserCollectionTools = []mcpTool{{
		Name: "my_collection",
		Description: "Your own private tables (collections): a database of your own that only you can read and write, for the data of an AI agent or an app. Actions: space (your table prefix, the limits and the field types), list, get (name), " +
			"create (name, fields, optional indexes), update (name + fields and/or indexes), delete (name; drops the table and its data). " +
			"A table is <prefix><name> (eg. u7k2m9qxa_notes): give the short name (letters, digits, underscore, at most 40 characters); the full name is returned and is what the record tools take as collection. " +
			"A field is {name, type, required?, ...options}: types text (min, max, pattern), number (min, max, onlyInt), bool, email, url, date, select (values, maxSelect), json, editor, autodate (onCreate, onUpdate), geoPoint, relation (collection: the short name of another table of yours, maxSelect). " +
			"update: fields lists fields to add or change (renameFrom renames a field and keeps its data); fields that are not listed stay unless dropMissing is true. indexes: [{fields: [names], unique}] replaces the indexes. " +
			"Then store data with record_create, read it with records_list / record_get (filter, sort, expand), change it with record_update and delete it with record_delete, using the full table name as collection. The access rules are fixed: only you can use your tables.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"action":      actions("space", "list", "get", "create", "update", "delete"),
			"name":        str("The table name (short, or with your prefix)."),
			"fields":      list("create / update: the fields."),
			"indexes":     list("create / update: [{fields: [field names], unique: bool}]."),
			"dropMissing": boolean("update: remove the fields that are not in fields (their data is lost)."),
		}, "required": []string{"action"}},
		NoScopeArgs: true,
		Handler:     mcpMyCollection,
	}}
}

func mcpMyCollection(e *core.RequestEvent, args json.RawMessage) (any, error) {
	action, _, body, err := mcpSplitAction(args)
	if err != nil {
		return nil, err
	}
	switch action {
	case "space":
		return mcpDispatchJSON(e, http.MethodGet, "/api/my/space", nil, nil)
	case "list":
		return mcpDispatchJSON(e, http.MethodGet, "/api/my/collections", nil, nil)
	case "create":
		return mcpDispatchJSON(e, http.MethodPost, "/api/my/collections", nil, mcpPick(body, "name", "fields", "indexes"))
	}
	name, _ := body["name"].(string)
	if name == "" {
		return nil, mcpToolErr("name is required for action " + action + ".")
	}
	path := "/api/my/collections/" + url.PathEscape(name)
	switch action {
	case "get":
		return mcpDispatchJSON(e, http.MethodGet, path, nil, nil)
	case "update":
		return mcpDispatchJSON(e, http.MethodPatch, path, nil, mcpPick(body, "fields", "indexes", "dropMissing"))
	case "delete":
		if _, err := mcpDispatchJSON(e, http.MethodDelete, path, nil, nil); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "name": name}, nil
	default:
		return nil, mcpToolErr("action must be one of space, list, get, create, update, delete.")
	}
}
