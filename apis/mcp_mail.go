package apis

import (
	"encoding/json"
	"mime"
	"net/http"
	"net/url"

	"github.com/bosbase/bosbase-enterprise/core"
)

// MCP tools for the built-in mail service: thin wrappers around the /api/mail HTTP API (dispatched in-process), so
// the permissions and the isolation between the users are shared with the HTTP API.

var mcpMailTools []mcpTool

func init() {
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	integer := func(desc string) map[string]any { return map[string]any{"type": "integer", "description": desc} }
	boolean := func(desc string) map[string]any { return map[string]any{"type": "boolean", "description": desc} }
	strArr := func(desc string) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
	}
	actions := func(list ...string) map[string]any { return map[string]any{"type": "string", "enum": list} }
	obj := func(props map[string]any, required ...string) map[string]any {
		s := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			s["required"] = required
		}
		return s
	}

	mcpMailTools = []mcpTool{
		{
			Name:        "mail_status",
			Description: "Status of the built-in mail service: the host name, whether it receives mail (SMTP port) and the domains it serves.",
			InputSchema: obj(map[string]any{}),
			NoScopeArgs: true,
			Handler: func(e *core.RequestEvent, args json.RawMessage) (any, error) {
				return mcpDispatchJSON(e, http.MethodGet, "/api/mail/status", nil, nil)
			},
		},
		{
			Name: "mail_domain",
			Description: "Mail domains served by the built-in mail server. Actions: list, dns (the DNS records to publish for a domain: MX, SPF, DKIM, DMARC, PTR; check: true compares them with the published ones), " +
				"create / enable / disable / delete (superusers only).",
			InputSchema: obj(map[string]any{
				"action": actions("list", "dns", "create", "enable", "disable", "delete"),
				"domain": str("Domain name, eg. example.com."),
				"check":  boolean("dns: compare the expected records with the published DNS."),
			}, "action"),
			NoScopeArgs: true,
			Handler:     mcpMailDomain,
		},
		{
			Name: "mail_reserved",
			Description: "The exclusion list of the mailbox names regular users can't take (to stop people posing as the operator: admin@, support@, anything with the brand name). Superusers can always take them. " +
				"Actions: list, check (address: tells whether a regular user could not take it), add / remove (superusers only). " +
				"A pattern is a name (exact), word* (starts with), *word (ends with) or *word* (contains); dots, underscores, hyphens, +tags and trailing digits are ignored when comparing, so adm.in and admin2 match admin.",
			InputSchema: obj(map[string]any{
				"action":  actions("list", "check", "add", "remove"),
				"pattern": str("add: the name or pattern to exclude, eg. ceo or *bosbase*."),
				"note":    str("add: why."),
				"id":      str("remove: the id of the entry."),
				"address": str("check: an address or a name."),
			}, "action"),
			NoScopeArgs: true,
			Handler:     mcpMailReserved,
		},
		{
			Name: "mail_address",
			Description: "Your mail addresses (mailboxes) on the domains of the server. Actions: list, create (address, optional display name), delete (id). " +
				"Every mailbox is private: only its owner can read it. Superusers can pass owner (a user id) when creating and all: true when listing.",
			InputSchema: obj(map[string]any{
				"action":  actions("list", "create", "delete"),
				"id":      str("Address id (delete)."),
				"address": str("create: the full address, eg. me@example.com (the domain must be served by the server)."),
				"name":    str("create: display name used in the From header."),
				"owner":   str("create, superusers only: id of the user that owns the address."),
				"all":     boolean("list, superusers only: the addresses of all users."),
			}, "action"),
			NoScopeArgs: true,
			Handler:     mcpMailAddress,
		},
		{
			Name: "mail_messages",
			Description: "Read and manage the messages of your mailboxes (you never see the mail of other users). Actions: " +
				"list (filters: folder inbox|sent|spam|trash, address, unread, starred, search, page, perPage), get (id: full message with text, html, attachments list and the SPF/DKIM/DMARC results; marks it read), " +
				"attachment (id + index: base64 content), update (id + read, starred or folder), delete (id: moves to the trash, deletes a message that is already in the trash; permanent: true deletes at once), queue (state of your outgoing deliveries).",
			InputSchema: obj(map[string]any{
				"action":    actions("list", "get", "attachment", "update", "delete", "queue"),
				"id":        str("Message id."),
				"index":     integer("attachment: index of the attachment in the message."),
				"folder":    actions("inbox", "sent", "spam", "trash"),
				"address":   str("list: only the messages of one of your addresses."),
				"unread":    boolean("list: only unread messages."),
				"starred":   boolean("list: only starred messages; update: set the flag."),
				"read":      boolean("update: set the read flag."),
				"search":    str("list: search in the subject, sender and text."),
				"page":      integer("list: page."),
				"perPage":   integer("list: items per page."),
				"permanent": boolean("delete: delete at once instead of moving to the trash."),
				"all":       boolean("Superusers only: every user."),
			}, "action"),
			NoScopeArgs: true,
			Handler:     mcpMailMessages,
		},
		{
			Name: "mail_send",
			Description: "Send an e-mail from one of your addresses (create one with mail_address first). The message is stored in your Sent folder, delivered at once to the addresses hosted on this server and queued (with retries) for the others, DKIM signed. " +
				"Limits: 50 recipients, 25MB, 100 messages per hour per user.",
			InputSchema: obj(map[string]any{
				"from":        str("Sender: one of your addresses (default: your first address)."),
				"to":          strArr("Recipients."),
				"cc":          strArr("Cc recipients."),
				"bcc":         strArr("Bcc recipients."),
				"subject":     str("Subject."),
				"text":        str("Plain text body."),
				"html":        str("HTML body (optional, sent together with the text)."),
				"inReplyTo":   str("Message-ID of the message you answer."),
				"attachments": map[string]any{"type": "array", "description": "Attachments [{filename, contentType, contentBase64}].", "items": map[string]any{"type": "object"}},
			}, "to"),
			NoScopeArgs: true,
			Handler: func(e *core.RequestEvent, args json.RawMessage) (any, error) {
				body := map[string]any{}
				if err := json.Unmarshal(args, &body); err != nil {
					return nil, mcpToolErr("Invalid arguments.")
				}
				return mcpDispatchJSON(e, http.MethodPost, "/api/mail/send", nil, body)
			},
		},
	}
}

func mcpMailReserved(e *core.RequestEvent, args json.RawMessage) (any, error) {
	action, id, body, err := mcpSplitAction(args)
	if err != nil {
		return nil, err
	}
	switch action {
	case "list":
		return mcpDispatchJSON(e, http.MethodGet, "/api/mail/reserved", nil, nil)
	case "check":
		return mcpDispatchJSON(e, http.MethodGet, "/api/mail/reserved/check", mcpQueryFromBody(body, "address"), nil)
	case "add":
		return mcpDispatchJSON(e, http.MethodPost, "/api/mail/reserved", nil, mcpPick(body, "pattern", "note"))
	case "remove":
		if id == "" {
			return nil, mcpToolErr("id is required for action remove.")
		}
		if _, err := mcpDispatchJSON(e, http.MethodDelete, "/api/mail/reserved/"+url.PathEscape(id), nil, nil); err != nil {
			return nil, err
		}
		return map[string]any{"removed": true, "id": id}, nil
	default:
		return nil, mcpToolErr("action must be one of list, check, add, remove.")
	}
}

func mcpMailDomain(e *core.RequestEvent, args json.RawMessage) (any, error) {
	action, _, body, err := mcpSplitAction(args)
	if err != nil {
		return nil, err
	}
	domain, _ := body["domain"].(string)
	need := func() error {
		if domain == "" {
			return mcpToolErr("domain is required for action " + action + ".")
		}
		return nil
	}
	switch action {
	case "list":
		return mcpDispatchJSON(e, http.MethodGet, "/api/mail/domains", nil, nil)
	case "create":
		return mcpDispatchJSON(e, http.MethodPost, "/api/mail/domains", nil, map[string]any{"domain": domain})
	case "dns":
		if err := need(); err != nil {
			return nil, err
		}
		return mcpDispatchJSON(e, http.MethodGet, "/api/mail/domains/"+url.PathEscape(domain)+"/dns", mcpQueryFromBody(body, "check"), nil)
	case "enable", "disable":
		if err := need(); err != nil {
			return nil, err
		}
		if _, err := mcpDispatchJSON(e, http.MethodPatch, "/api/mail/domains/"+url.PathEscape(domain), nil, map[string]any{"enabled": action == "enable"}); err != nil {
			return nil, err
		}
		return map[string]any{"domain": domain, "enabled": action == "enable"}, nil
	case "delete":
		if err := need(); err != nil {
			return nil, err
		}
		if _, err := mcpDispatchJSON(e, http.MethodDelete, "/api/mail/domains/"+url.PathEscape(domain), nil, nil); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "domain": domain}, nil
	default:
		return nil, mcpToolErr("action must be one of list, dns, create, enable, disable, delete.")
	}
}

func mcpMailAddress(e *core.RequestEvent, args json.RawMessage) (any, error) {
	action, id, body, err := mcpSplitAction(args)
	if err != nil {
		return nil, err
	}
	switch action {
	case "list":
		return mcpDispatchJSON(e, http.MethodGet, "/api/mail/addresses", mcpQueryFromBody(body, "all"), nil)
	case "create":
		return mcpDispatchJSON(e, http.MethodPost, "/api/mail/addresses", nil, body)
	case "delete":
		if err := mcpRequireId(id, action); err != nil {
			return nil, err
		}
		if _, err := mcpDispatchJSON(e, http.MethodDelete, "/api/mail/addresses/"+url.PathEscape(id), nil, nil); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "id": id}, nil
	default:
		return nil, mcpToolErr("action must be one of list, create, delete.")
	}
}

func mcpMailMessages(e *core.RequestEvent, args json.RawMessage) (any, error) {
	action, id, body, err := mcpSplitAction(args)
	if err != nil {
		return nil, err
	}
	switch action {
	case "list":
		return mcpDispatchJSON(e, http.MethodGet, "/api/mail/messages", mcpQueryFromBody(body, "folder", "address", "unread", "starred", "search", "page", "perPage", "all"), nil)
	case "queue":
		return mcpDispatchJSON(e, http.MethodGet, "/api/mail/queue", mcpQueryFromBody(body, "all"), nil)
	}
	if err := mcpRequireId(id, action); err != nil {
		return nil, err
	}
	path := "/api/mail/messages/" + url.PathEscape(id)
	switch action {
	case "get":
		return mcpDispatchJSON(e, http.MethodGet, path, nil, nil)
	case "attachment":
		idx, ok := body["index"].(float64)
		if !ok {
			return nil, mcpToolErr("index is required for action attachment.")
		}
		call := &mcpApiCall{Method: http.MethodGet, Path: path + "/attachments/" + url.PathEscape(jsonInt(idx))}
		resp, err := mcpApiDispatch(e, call)
		if err != nil {
			return nil, err
		}
		if ok, _ := resp["ok"].(bool); !ok {
			return mcpApiResult(resp)
		}
		return map[string]any{"filename": mcpFilenameOf(resp), "contentType": resp["contentType"], "size": resp["size"], "base64": resp["base64"], "text": resp["text"], "truncated": resp["truncated"]}, nil
	case "update":
		return mcpDispatchJSON(e, http.MethodPatch, path, nil, mcpPick(body, "read", "starred", "folder"))
	case "delete":
		return mcpDispatchJSON(e, http.MethodDelete, path, mcpQueryFromBody(body, "permanent"), nil)
	default:
		return nil, mcpToolErr("action must be one of list, get, attachment, update, delete, queue.")
	}
}

func jsonInt(f float64) string {
	b, _ := json.Marshal(int(f))
	return string(b)
}

func mcpPick(body map[string]any, keys ...string) map[string]any {
	out := map[string]any{}
	for _, k := range keys {
		if v, ok := body[k]; ok {
			out[k] = v
		}
	}
	return out
}

func mcpFilenameOf(resp map[string]any) string {
	cd, _ := resp["contentDisposition"].(string)
	if _, params, err := mime.ParseMediaType(cd); err == nil {
		return params["filename"]
	}
	return ""
}
