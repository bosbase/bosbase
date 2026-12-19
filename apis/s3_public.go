package apis

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/s3gateway"
	"github.com/bosbase/bosbase-enterprise/tools/router"
)

// Public access rules of the built-in S3 server.
//
// By default every request to the S3 server needs the key of a BosBase user. A user can make an object (or a folder
// prefix) of the buckets they own public: anybody on the internet can then download it, without any key, from
// <endpoint>/<bucket>/<key> (like a CDN origin). Public access is read-only (GET/HEAD, ranges included): there is no
// public listing and no public write. Users manage only the rules of their own buckets, superusers all of them.

func bindS3PublicApi(app core.App, sub *router.RouterGroup[*core.RequestEvent], store *s3gateway.Store) {
	app.OnRecordAfterDeleteSuccess().BindFunc(func(e *core.RecordEvent) error {
		if e.Record.Collection().IsAuth() {
			if err := store.DeletePublicRulesByOwner(context.Background(), e.Record.Id); err != nil {
				e.App.Logger().Warn("Failed to remove the public S3 rules of a deleted user", "user", e.Record.Id, "error", err)
			}
		}
		return e.Next()
	})

	sub.GET("/public", s3PublicList(store))
	sub.POST("/public", s3PublicCreate(store))
	sub.DELETE("/public/{id}", s3PublicDelete(store))
}

func s3PublicItem(r *s3gateway.PublicRule) map[string]any {
	base := ""
	if st := s3gateway.CurrentStatus(); st != nil {
		base = st.PublicURL
	}
	return map[string]any{
		"id":      r.Id,
		"owner":   r.Owner,
		"bucket":  r.Bucket,
		"prefix":  r.Prefix,
		"folder":  r.Prefix == "" || strings.HasSuffix(r.Prefix, "/"),
		"url":     s3gateway.PublicURL(base, r.Bucket, r.Prefix),
		"created": r.Created,
	}
}

func s3PublicList(store *s3gateway.Store) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		all := e.HasSuperuserAuth() && e.Request.URL.Query().Get("all") == "true"
		rules, err := store.PublicRules(e.Auth.Id, all)
		if err != nil {
			return e.InternalServerError("Failed to list the public access rules.", err)
		}
		items := make([]map[string]any, 0, len(rules))
		for _, r := range rules {
			items = append(items, s3PublicItem(r))
		}
		return e.JSON(http.StatusOK, map[string]any{"items": items})
	}
}

func s3PublicCreate(store *s3gateway.Store) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		if s3gateway.CurrentStatus() == nil {
			return e.BadRequestError("The built-in S3 server is disabled.", nil)
		}
		payload := struct {
			Bucket   string `json:"bucket"`
			Prefix   string `json:"prefix"`
			ObjectId string `json:"objectId"`
		}{}
		if err := e.BindBody(&payload); err != nil {
			return e.BadRequestError("Failed to read the request body.", err)
		}
		bucket, prefix := strings.TrimSpace(payload.Bucket), payload.Prefix

		// a file of the storage API stored on the built-in S3 server
		if id := strings.TrimSpace(payload.ObjectId); id != "" {
			row := struct {
				Owner        string `db:"owner"`
				ProviderName string `db:"providerName"`
				Bucket       string `db:"bucket"`
				Key          string `db:"key"`
				Status       string `db:"status"`
			}{}
			err := e.App.DB().NewQuery("SELECT [[owner]], [[providerName]], [[bucket]], [[key]], [[status]] FROM {{_storage_objects}} WHERE [[id]] = {:id}").
				Bind(dbx.Params{"id": id}).One(&row)
			if err != nil || (row.Owner != e.Auth.Id && !e.HasSuperuserAuth()) {
				return e.NotFoundError("File not found.", nil)
			}
			if !strings.EqualFold(row.ProviderName, s3gateway.ProviderName) {
				return e.BadRequestError("The file isn't stored on the built-in S3 server.", nil)
			}
			if row.Status != "uploaded" {
				return e.BadRequestError("The file isn't uploaded.", nil)
			}
			bucket, prefix = row.Bucket, row.Key
		}

		if bucket == "" {
			return e.BadRequestError("The bucket is required.", nil)
		}
		if err := s3gateway.ValidatePrefix(prefix); err != nil {
			return e.BadRequestError(err.Error(), nil)
		}

		ctx := e.Request.Context()
		bucketOwner, err := s3gateway.BucketOwner(ctx, bucket)
		if err != nil {
			return e.NotFoundError("Bucket not found.", nil)
		}
		if !e.HasSuperuserAuth() {
			if bucket == s3gateway.DefaultBucket {
				// the default bucket is shared: the files of a user live under u/<userId>/
				if !strings.HasPrefix(prefix, "u/"+e.Auth.Id+"/") {
					return e.ForbiddenError("In the shared bucket you can only publish your own files (keys starting with u/"+e.Auth.Id+"/).", nil)
				}
			} else if bucketOwner != s3gateway.Principal(e.Auth.Id) {
				return e.NotFoundError("Bucket not found.", nil)
			}
		}

		rule, err := store.AddPublicRule(ctx, e.Auth.Id, bucket, bucketOwner, prefix)
		if err != nil {
			return e.InternalServerError("Failed to create the public access rule.", err)
		}
		return e.JSON(http.StatusOK, s3PublicItem(rule))
	}
}

func s3PublicDelete(store *s3gateway.Store) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		rule, err := store.FindPublicRule(e.Request.PathValue("id"))
		if err != nil || (rule.Owner != e.Auth.Id && !e.HasSuperuserAuth()) {
			return e.NotFoundError("Rule not found.", nil)
		}
		if err := store.DeletePublicRule(e.Request.Context(), rule.Id); err != nil {
			return e.InternalServerError("Failed to remove the public access rule.", err)
		}
		return e.NoContent(http.StatusNoContent)
	}
}

// mcpS3Public implements the s3_public_access tool.
func mcpS3Public(e *core.RequestEvent, args json.RawMessage) (any, error) {
	action, id, body, err := mcpSplitAction(args)
	if err != nil {
		return nil, err
	}
	switch action {
	case "list":
		return mcpDispatchJSON(e, http.MethodGet, "/api/s3/public", mcpQueryFromBody(body, "all"), nil)
	case "make_public":
		return mcpDispatchJSON(e, http.MethodPost, "/api/s3/public", nil, body)
	case "make_private":
		if id == "" {
			// find the rule from objectId, or bucket and prefix
			res, err := mcpDispatchJSON(e, http.MethodGet, "/api/s3/public", mcpQueryFromBody(body, "all"), nil)
			if err != nil {
				return nil, err
			}
			bucket, _ := body["bucket"].(string)
			prefix, _ := body["prefix"].(string)
			if oid, _ := body["objectId"].(string); oid != "" {
				obj, err := mcpDispatchJSON(e, http.MethodGet, "/api/storage/objects/"+oid, nil, nil)
				if err != nil {
					return nil, err
				}
				if m, ok := obj.(map[string]any); ok {
					bucket, _ = m["bucket"].(string)
					prefix, _ = m["key"].(string)
				}
			}
			if m, ok := res.(map[string]any); ok {
				if items, ok := m["items"].([]any); ok {
					for _, it := range items {
						r, _ := it.(map[string]any)
						if r["bucket"] == bucket && r["prefix"] == prefix {
							id, _ = r["id"].(string)
						}
					}
				}
			}
			if id == "" {
				return nil, mcpToolErr("No public access rule matches: pass id, objectId or bucket and prefix of an existing rule (see action list).")
			}
		}
		if _, err := mcpDispatchJSON(e, http.MethodDelete, "/api/s3/public/"+id, nil, nil); err != nil {
			return nil, err
		}
		return map[string]any{"removed": true, "id": id}, nil
	default:
		return nil, mcpToolErr("action must be one of list, make_public, make_private.")
	}
}
