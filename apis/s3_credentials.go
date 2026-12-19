package apis

import (
	"net/http"
	"strings"

	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/s3gateway"
	"github.com/bosbase/bosbase-enterprise/tools/router"
	"github.com/versity/versitygw/auth"
)

// Credentials of the built-in S3 server (see the s3gateway package).
//
// Every BosBase user manages its own S3 access keys. The S3 server isolates
// the users: a key only sees and accesses the buckets it created. Superusers
// can list and revoke every key and read the root credentials.

func bindS3Api(app core.App, rg *router.RouterGroup[*core.RequestEvent]) {
	store := s3gateway.NewStore(app)

	// revoke the S3 keys of the deleted users
	app.OnRecordAfterDeleteSuccess().BindFunc(func(e *core.RecordEvent) error {
		if e.Record.Collection().IsAuth() {
			if err := store.DeleteByOwner(e.Record.Id); err != nil {
				e.App.Logger().Warn("Failed to revoke the S3 keys of a deleted user", "user", e.Record.Id, "error", err)
			}
		}
		return e.Next()
	})

	sub := rg.Group("/s3").Bind(RequireAuth())

	sub.GET("/status", s3Status)
	sub.GET("/credentials", s3CredentialsList(store))
	sub.POST("/credentials", s3CredentialCreate(store))
	sub.DELETE("/credentials/{id}", s3CredentialDelete(store))
	sub.GET("/root", s3Root).Bind(RequireSuperuserAuth())

	bindS3PublicApi(app, sub, store)
}

func s3Status(e *core.RequestEvent) error {
	st := s3gateway.CurrentStatus()
	if st == nil {
		return e.JSON(http.StatusOK, map[string]any{
			"enabled": false,
			"message": "The built-in S3 server is disabled. Start BosBase with --s3 <addr> (eg. --s3 :9000) to enable it.",
		})
	}

	scheme := "http"
	if st.TLS {
		scheme = "https"
	}
	res := map[string]any{
		"enabled":   true,
		"addr":      st.Addr,
		"scheme":    scheme,
		"region":    st.Region,
		"pathStyle": true,
		"hint":      "Use the host of this server with the port of addr as the S3 endpoint, path style addressing and the region above.",
	}
	if e.HasSuperuserAuth() {
		res["dir"] = st.Dir
		res["metadata"] = st.Metadata
		res["rootAccessKey"] = st.RootAccess
	}
	return e.JSON(http.StatusOK, res)
}

func s3CredentialsList(store *s3gateway.Store) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		all := e.HasSuperuserAuth() && e.Request.URL.Query().Get("all") == "true"
		items, err := store.List(e.Auth.Id, all)
		if err != nil {
			return e.InternalServerError("Failed to list the S3 credentials.", err)
		}
		return e.JSON(http.StatusOK, map[string]any{"items": items})
	}
}

func s3CredentialCreate(store *s3gateway.Store) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		if s3gateway.CurrentStatus() == nil {
			return e.BadRequestError("The built-in S3 server is disabled.", nil)
		}

		payload := struct {
			Name string `json:"name"`
			Role string `json:"role"`
		}{}
		if err := e.BindBody(&payload); err != nil {
			return e.BadRequestError("Failed to read the request body.", err)
		}

		name := strings.TrimSpace(payload.Name)
		if len(name) > 100 {
			return e.BadRequestError("The name is too long (max 100 characters).", nil)
		}

		role := auth.RoleUserPlus
		if payload.Role != "" && payload.Role != string(auth.RoleUserPlus) {
			// only superusers can issue keys with more or fewer privileges
			if !e.HasSuperuserAuth() {
				return e.ForbiddenError("Only superusers can choose the role of an S3 key.", nil)
			}
			role = auth.Role(payload.Role)
		}

		acc, secret, err := store.Issue(e.Auth.Id, e.Auth.Collection().Name, name, role)
		if err != nil {
			return e.InternalServerError("Failed to create the S3 credentials.", err)
		}

		return e.JSON(http.StatusOK, map[string]any{
			"id":        acc.Id,
			"name":      acc.Name,
			"role":      acc.Role,
			"accessKey": acc.Access,
			"secretKey": secret,
			"created":   acc.Created,
			"warning":   "Store the secret key now: it can't be displayed again.",
		})
	}
}

func s3CredentialDelete(store *s3gateway.Store) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		acc, err := store.Find(e.Request.PathValue("id"))
		if err != nil {
			return e.NotFoundError("Credential not found.", nil)
		}
		if acc.Owner != e.Auth.Id && !e.HasSuperuserAuth() {
			return e.NotFoundError("Credential not found.", nil)
		}
		if acc.Owner == "" && acc.Name == s3gateway.RootName {
			return e.BadRequestError("The root credential can't be deleted.", nil)
		}
		if err := store.Delete(acc.Id); err != nil {
			return e.InternalServerError("Failed to delete the S3 credentials.", err)
		}
		return e.NoContent(http.StatusNoContent)
	}
}

func s3Root(e *core.RequestEvent) error {
	access, secret := s3gateway.RootCredentials()
	if access == "" {
		return e.BadRequestError("The built-in S3 server is disabled.", nil)
	}
	return e.JSON(http.StatusOK, map[string]any{"accessKey": access, "secretKey": secret})
}
