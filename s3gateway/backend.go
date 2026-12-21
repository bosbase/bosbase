package s3gateway

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/versity/versitygw/auth"
	"github.com/versity/versitygw/backend"
	"github.com/versity/versitygw/s3api/utils"
	"github.com/versity/versitygw/s3err"
)

// guardedBackend wraps the storage backend and refuses the bucket policies that would let anybody who has no
// BosBase S3 key use a bucket. Every request must be signed with the key of a BosBase user: a policy with a wildcard
// principal would make a bucket public (anonymous requests are matched against the policy by the gateway).
type guardedBackend struct {
	backend.Backend
}

var errPublicPolicy = s3err.APIError{
	Code:           "MalformedPolicy",
	Description:    "Bucket policies for anonymous or wildcard principals are not allowed on this server.",
	HTTPStatusCode: http.StatusBadRequest,
}

func (g guardedBackend) PutBucketPolicy(ctx context.Context, bucket string, policy []byte) error {
	if isPublicPolicy(policy) {
		return errPublicPolicy
	}
	return g.Backend.PutBucketPolicy(ctx, bucket, policy)
}

// isPublicPolicy reports whether the policy can apply to everybody: a "*" principal (in any of its forms), a
// NotPrincipal element, or a document that can't be parsed.
func isPublicPolicy(policy []byte) bool {
	var doc struct {
		Statement json.RawMessage `json:"Statement"`
	}
	if err := json.Unmarshal(policy, &doc); err != nil {
		return true
	}
	var statements []map[string]any
	if err := json.Unmarshal(doc.Statement, &statements); err != nil {
		var one map[string]any
		if err := json.Unmarshal(doc.Statement, &one); err != nil {
			return true
		}
		statements = []map[string]any{one}
	}
	for _, st := range statements {
		if _, ok := st["NotPrincipal"]; ok {
			return true
		}
		if containsWildcard(st["Principal"]) {
			return true
		}
	}
	return false
}

func containsWildcard(v any) bool {
	switch t := v.(type) {
	case string:
		return t == "*"
	case []any:
		for _, e := range t {
			if containsWildcard(e) {
				return true
			}
		}
	case map[string]any:
		for _, e := range t {
			if containsWildcard(e) {
				return true
			}
		}
	}
	return false
}

// Deny anonymous policy evaluation without removing stored public rules.
func (g guardedBackend) GetBucketPolicy(ctx context.Context, bucket string) ([]byte, error) {
	if core.SuperuserOnly() {
		account, ok := ctx.Value(string(utils.ContextKeyAccount)).(auth.Account)
		if !ok || account.Access == "" {
			return nil, s3err.GetAPIError(s3err.ErrAccessDenied)
		}
	}
	return g.Backend.GetBucketPolicy(ctx, bucket)
}
