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
			"Sharing (owner): share (name, user: id or e-mail, permission read|write; read = list and view the records, write = also create, update and delete records), shares (name: who has access), unshare (name, user). " +
			"Tables shared with you: shared (lists them with their fields and your permission; with name: one table), leave (name: give up your access). You use a shared table with the record tools and its full name, as your own. Fields, indexes, sharing and delete stay with the owner. " +
			"Limits (tables, fields, shares, records per table, storage MB) are set by the operator: space shows yours and your usage; a table that reached the storage or record limit refuses new records until you delete data. " +
			"Then store data with record_create, read it with records_list / record_get (filter, sort, expand), change it with record_update and delete it with record_delete, using the full table name as collection. The access rules are fixed: only you can use your tables.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"action":      actions("space", "list", "get", "create", "update", "delete", "share", "shares", "unshare", "shared", "leave"),
			"user":        str("share / unshare: the user (id or e-mail)."),
			"permission":  actions("read", "write"),
			"name":        str("The table name (short, or with your prefix)."),
			"fields":      list("create / update: the fields."),
			"indexes":     list("create / update: [{fields: [field names], unique: bool}]."),
			"dropMissing": boolean("update: remove the fields that are not in fields (their data is lost)."),
		}, "required": []string{"action"}},
		NoScopeArgs: true,
		Handler:     mcpMyCollection,
	}, {
		Name: "user_collection_limits",
		Description: "Superusers: the limits of the private collections of the users (tables, fields, shares, records per table and storage in MB). " +
			"There are general limits (they apply to every user) and limits of a single user; a value of the user wins over the general value, which wins over the server default. Use -1 for unlimited and null to inherit. " +
			"Actions: get (without user: the server defaults, the general limits and every user override; with user (id or e-mail): the effective limits and the usage), " +
			"set (storageMB, maxRecords, maxCollections, maxFields, maxShares and an optional note; without user or with user \"general\": the general limits), clear (user: removes the override of the user, or the general limits with \"general\"), usage (who uses the most storage).",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"action":         actions("get", "set", "clear", "usage"),
			"user":           str("A user id or e-mail, or \"general\"."),
			"storageMB":      map[string]any{"type": []string{"integer", "null"}, "description": "Total size of the tables of a user in MB (-1 unlimited, null inherit)."},
			"maxRecords":     map[string]any{"type": []string{"integer", "null"}, "description": "Records per table."},
			"maxCollections": map[string]any{"type": []string{"integer", "null"}, "description": "Tables per user."},
			"maxFields":      map[string]any{"type": []string{"integer", "null"}, "description": "Fields per table."},
			"maxShares":      map[string]any{"type": []string{"integer", "null"}, "description": "Users a table can be shared with."},
			"note":           str("Why."),
		}, "required": []string{"action"}},
		SuperuserOnly: true,
		NoScopeArgs:   true,
		Handler:       mcpUserCollectionLimits,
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
	case "shared":
		if n, _ := body["name"].(string); n != "" {
			return mcpDispatchJSON(e, http.MethodGet, "/api/my/shared/"+url.PathEscape(n), nil, nil)
		}
		return mcpDispatchJSON(e, http.MethodGet, "/api/my/shared", nil, nil)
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
	case "shares":
		return mcpDispatchJSON(e, http.MethodGet, path+"/shares", nil, nil)
	case "share":
		return mcpDispatchJSON(e, http.MethodPut, path+"/shares", nil, mcpPick(body, "user", "permission"))
	case "unshare":
		user, _ := body["user"].(string)
		if user == "" {
			return nil, mcpToolErr("user is required for action unshare.")
		}
		if _, err := mcpDispatchJSON(e, http.MethodDelete, path+"/shares/"+url.PathEscape(user), nil, nil); err != nil {
			return nil, err
		}
		return map[string]any{"unshared": true, "name": name, "user": user}, nil
	case "leave":
		if _, err := mcpDispatchJSON(e, http.MethodDelete, "/api/my/shared/"+url.PathEscape(name), nil, nil); err != nil {
			return nil, err
		}
		return map[string]any{"left": true, "name": name}, nil
	default:
		return nil, mcpToolErr("action must be one of space, list, get, create, update, delete, share, shares, unshare, shared, leave.")
	}
}

func mcpUserCollectionLimits(e *core.RequestEvent, args json.RawMessage) (any, error) {
	action, _, body, err := mcpSplitAction(args)
	if err != nil {
		return nil, err
	}
	user, _ := body["user"].(string)
	switch action {
	case "get":
		if user == "" {
			return mcpDispatchJSON(e, http.MethodGet, "/api/admin/user-collections/limits", nil, nil)
		}
		return mcpDispatchJSON(e, http.MethodGet, "/api/admin/user-collections/limits/"+url.PathEscape(user), nil, nil)
	case "set":
		return mcpDispatchJSON(e, http.MethodPut, "/api/admin/user-collections/limits", nil, mcpPick(body, "user", "storageMB", "maxRecords", "maxCollections", "maxFields", "maxShares", "note"))
	case "clear":
		if user == "" {
			user = "general"
		}
		if _, err := mcpDispatchJSON(e, http.MethodDelete, "/api/admin/user-collections/limits/"+url.PathEscape(user), nil, nil); err != nil {
			return nil, err
		}
		return map[string]any{"cleared": true, "user": user}, nil
	case "usage":
		return mcpDispatchJSON(e, http.MethodGet, "/api/admin/user-collections/usage", nil, nil)
	default:
		return nil, mcpToolErr("action must be one of get, set, clear, usage.")
	}
}
