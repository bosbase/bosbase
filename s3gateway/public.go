package s3gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"dbx"
	"github.com/versity/versitygw/backend"
)

// Public access rules.
//
// Every request to the S3 server needs the key of a BosBase user, except for the objects a user made public:
// a rule (bucket + key or folder prefix) is turned into a read-only bucket policy (s3:GetObject for everybody,
// no listing, no write) that the gateway evaluates for the anonymous requests. The policies can't be set through
// the S3 API (see guardedBackend), only through the rules of the BosBase API.

const (
	publicRulesTable = "_s3_public_rules"
	// policySidPrefix marks the policy statements managed by the rules.
	policySidPrefix = "bosbase-public-"
)

// ErrNoBucket is returned when a bucket doesn't exist.
var ErrNoBucket = errors.New("bucket not found")

// PublicRule makes the objects of a bucket readable by everybody.
type PublicRule struct {
	Id          string `db:"id" json:"id"`
	Owner       string `db:"owner" json:"owner"`
	Bucket      string `db:"bucket" json:"bucket"`
	BucketOwner string `db:"bucketOwner" json:"-"`
	// Prefix is an object key, a folder prefix (ends with "/") or empty (the whole bucket).
	Prefix  string `db:"prefix" json:"prefix"`
	Created string `db:"created" json:"created"`
}

const publicRuleColumns = `[[id]], [[owner]], [[bucket]], [[bucketOwner]], [[prefix]], [[created]]::text AS [[created]]`

var (
	rawBackend atomic.Pointer[rawHolder]
	policyMu   sync.Mutex
)

type rawHolder struct{ be backend.Backend }

// ValidatePrefix checks the key or the folder prefix of a rule.
func ValidatePrefix(prefix string) error {
	if len(prefix) > 1024 {
		return errors.New("the prefix is too long (max 1024 bytes)")
	}
	if strings.ContainsAny(prefix, "*?\"\\") || strings.ContainsRune(prefix, 0) {
		return errors.New("the prefix can't contain the characters * ? \" or \\")
	}
	if strings.HasPrefix(prefix, "/") || strings.Contains(prefix, "//") {
		return errors.New("the prefix can't start with / or contain //")
	}
	for _, part := range strings.Split(prefix, "/") {
		if part == ".." || part == "." {
			return errors.New("the prefix can't contain . or .. segments")
		}
	}
	return nil
}

// PublicURL returns the address of a public object (or folder).
func PublicURL(base, bucket, prefix string) string {
	u := strings.TrimRight(base, "/") + "/" + bucket
	if prefix != "" {
		u += "/" + prefix
	}
	return u
}

// BucketOwner returns the S3 owner (principal or root access key) of a bucket.
func BucketOwner(ctx context.Context, bucket string) (string, error) {
	h := rawBackend.Load()
	if h == nil {
		return "", errors.New("the built-in S3 server is disabled")
	}
	buckets, err := h.be.ListBucketsAndOwners(ctx)
	if err != nil {
		return "", err
	}
	for _, b := range buckets {
		if b.Name == bucket {
			return b.Owner, nil
		}
	}
	return "", ErrNoBucket
}

// PublicRules lists the rules of an owner (all=true lists all of them).
func (s *Store) PublicRules(owner string, all bool) ([]*PublicRule, error) {
	items := []*PublicRule{}
	where, params := "[[owner]] = {:owner}", dbx.Params{"owner": owner}
	if all {
		where, params = "TRUE", dbx.Params{}
	}
	err := s.app.DB().NewQuery(fmt.Sprintf(
		"SELECT %s FROM {{%s}} WHERE %s ORDER BY [[created]] DESC", publicRuleColumns, publicRulesTable, where,
	)).Bind(params).All(&items)
	return items, err
}

// FindPublicRule returns a rule by id.
func (s *Store) FindPublicRule(id string) (*PublicRule, error) {
	r := &PublicRule{}
	err := s.app.DB().NewQuery(fmt.Sprintf(
		"SELECT %s FROM {{%s}} WHERE [[id]] = {:id}", publicRuleColumns, publicRulesTable,
	)).Bind(dbx.Params{"id": id}).One(r)
	return r, err
}

// AddPublicRule creates a rule (it returns the existing one when the target is already public) and applies it.
func (s *Store) AddPublicRule(ctx context.Context, owner, bucket, bucketOwner, prefix string) (*PublicRule, error) {
	if err := ValidatePrefix(prefix); err != nil {
		return nil, err
	}
	r := &PublicRule{}
	err := s.app.DB().NewQuery(fmt.Sprintf(`
		INSERT INTO {{%s}} ([[owner]], [[bucket]], [[bucketOwner]], [[prefix]])
		VALUES ({:owner}, {:bucket}, {:bucketOwner}, {:prefix})
		ON CONFLICT ([[bucket]], [[prefix]]) DO UPDATE SET [[owner]] = {{%s}}.[[owner]]
		RETURNING %s`, publicRulesTable, publicRulesTable, publicRuleColumns)).Bind(dbx.Params{
		"owner": owner, "bucket": bucket, "bucketOwner": bucketOwner, "prefix": prefix,
	}).One(r)
	if err != nil {
		return nil, err
	}
	if err := s.SyncPublicBucket(ctx, bucket); err != nil {
		_ = s.DeletePublicRule(ctx, r.Id)
		return nil, err
	}
	return r, nil
}

// DeletePublicRule removes a rule and applies the change.
func (s *Store) DeletePublicRule(ctx context.Context, id string) error {
	r, err := s.FindPublicRule(id)
	if err != nil {
		if isNoRows(err) {
			return nil
		}
		return err
	}
	if _, err := s.app.DB().NewQuery(fmt.Sprintf("DELETE FROM {{%s}} WHERE [[id]] = {:id}", publicRulesTable)).
		Bind(dbx.Params{"id": id}).Execute(); err != nil {
		return err
	}
	return s.SyncPublicBucket(ctx, r.Bucket)
}

// DeletePublicRulesByOwner removes the rules of a deleted BosBase user and applies the change.
func (s *Store) DeletePublicRulesByOwner(ctx context.Context, owner string) error {
	if owner == "" {
		return nil
	}
	rules, err := s.PublicRules(owner, false)
	if err != nil || len(rules) == 0 {
		return err
	}
	if _, err := s.app.DB().NewQuery(fmt.Sprintf("DELETE FROM {{%s}} WHERE [[owner]] = {:owner}", publicRulesTable)).
		Bind(dbx.Params{"owner": owner}).Execute(); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, r := range rules {
		if !seen[r.Bucket] {
			seen[r.Bucket] = true
			if err := s.SyncPublicBucket(ctx, r.Bucket); err != nil {
				return err
			}
		}
	}
	return nil
}

// SyncPublicBuckets applies the rules of all the buckets (on startup).
func (s *Store) SyncPublicBuckets(ctx context.Context) error {
	var buckets []string
	if err := s.app.DB().NewQuery(fmt.Sprintf("SELECT DISTINCT [[bucket]] FROM {{%s}}", publicRulesTable)).Column(&buckets); err != nil {
		return err
	}
	var firstErr error
	for _, b := range buckets {
		if err := s.SyncPublicBucket(ctx, b); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// SyncPublicBucket rebuilds the managed statements of the policy of a bucket from its rules. The statements that
// aren't managed by the rules are kept as they are.
func (s *Store) SyncPublicBucket(ctx context.Context, bucket string) error {
	h := rawBackend.Load()
	if h == nil {
		return nil // the S3 server is disabled: the rules are applied when it starts
	}
	policyMu.Lock()
	defer policyMu.Unlock()

	currentOwner, ownerErr := BucketOwner(ctx, bucket)
	if ownerErr != nil && !errors.Is(ownerErr, ErrNoBucket) {
		return ownerErr
	}

	var rules []*PublicRule
	if ownerErr == nil {
		all := []*PublicRule{}
		if err := s.app.DB().NewQuery(fmt.Sprintf(
			"SELECT %s FROM {{%s}} WHERE [[bucket]] = {:bucket} ORDER BY [[prefix]]", publicRuleColumns, publicRulesTable,
		)).Bind(dbx.Params{"bucket": bucket}).All(&all); err != nil {
			return err
		}
		for _, r := range all {
			// a rule of a previous owner of a deleted bucket must not open the new one
			if r.BucketOwner == currentOwner {
				rules = append(rules, r)
			}
		}
	}

	existing, err := h.be.GetBucketPolicy(ctx, bucket)
	if err != nil {
		existing = nil // no policy (or no bucket)
	}
	var kept []any
	if len(existing) > 0 {
		var doc struct {
			Statement []any `json:"Statement"`
		}
		if json.Unmarshal(existing, &doc) == nil {
			for _, st := range doc.Statement {
				if m, ok := st.(map[string]any); ok {
					if sid, _ := m["Sid"].(string); strings.HasPrefix(sid, policySidPrefix) {
						continue
					}
				}
				kept = append(kept, st)
			}
		}
	}

	statements := kept
	for i, r := range rules {
		resource := "arn:aws:s3:::" + bucket + "/" + r.Prefix
		if r.Prefix == "" || strings.HasSuffix(r.Prefix, "/") {
			resource += "*"
		}
		statements = append(statements, map[string]any{
			"Sid":       fmt.Sprintf("%s%d", policySidPrefix, i),
			"Effect":    "Allow",
			"Principal": "*",
			"Action":    "s3:GetObject",
			"Resource":  resource,
		})
	}

	if ownerErr != nil {
		return nil // the bucket doesn't exist
	}
	if len(statements) == 0 {
		if len(existing) == 0 {
			return nil
		}
		return h.be.DeleteBucketPolicy(ctx, bucket)
	}
	policy, err := json.Marshal(map[string]any{"Version": "2012-10-17", "Statement": statements})
	if err != nil {
		return err
	}
	return h.be.PutBucketPolicy(ctx, bucket, policy)
}
