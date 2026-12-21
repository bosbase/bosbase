package apis

import (
	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/tools/hook"
)

func superuserOnly() *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id:       "pbSuperuserOnly",
		Priority: DefaultSecurityHeadersMiddlewarePriority + 1,
		Func: func(e *core.RequestEvent) error {
			if !core.SuperuserOnly() {
				return e.Next()
			}
			e.Response.Header().Set("Cache-Control", "private, no-store")
			if e.HasSuperuserAuth() {
				e.Response.Header().Set("X-BosBase-Superuser-Only", "true")
				return e.Next()
			}
			// Match only the registered routes. Custom routes and public collection rules
			// must not grant access while the server is restricted.
			switch e.Request.Pattern {
			case "GET /_/{path...}", "GET /api/health":
				return e.Next()
			case "GET /api/collections/{collection}/auth-methods",
				"POST /api/collections/{collection}/auth-with-password",
				"POST /api/collections/{collection}/auth-with-token",
				"POST /api/collections/{collection}/request-otp",
				"POST /api/collections/{collection}/auth-with-otp",
				"POST /api/collections/{collection}/request-password-reset",
				"POST /api/collections/{collection}/confirm-password-reset",
				"POST /api/collections/{collection}/request-verification",
				"POST /api/collections/{collection}/confirm-verification",
				"POST /api/collections/{collection}/confirm-email-change":
				if collection, err := findAuthCollection(e); err == nil && collection.Name == core.CollectionNameSuperusers {
					return e.Next()
				}
			case "GET /api/files/{collection}/{recordId}/{filename}", "GET /api/backups/{key}":
				token := e.Request.URL.Query().Get("token")
				if token != "" {
					record, err := e.App.FindAuthRecordByToken(token, core.TokenTypeFile)
					if err == nil && record.IsSuperuser() {
						return e.Next()
					}
				}
			}
			return e.ForbiddenError("Only superusers can access this server.", nil)
		},
	}
}
