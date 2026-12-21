// Package s3gateway runs a production grade S3 compatible object storage
// server inside BosBase.
//
// The server is the embeddable versitygw gateway on top of the POSIX backend:
// the buckets are plain directories and the objects plain files under the
// configured directory of the machine running BosBase.
//
// The S3 credentials are issued to the BosBase users and stored in the
// _s3_accounts table (secrets encrypted with the app encryption key).
// Every user gets the "userplus" S3 role: it can create buckets and only sees
// and accesses the buckets it owns, so the data of the users stays isolated.
package s3gateway

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/tools/security"
	"github.com/versity/versitygw/auth"
)

const (
	accountsTable = "_s3_accounts"

	secretEncryptedPrefix = "enc:"
	secretPlainPrefix     = "plain:"

	// RootName is the name of the persisted root account.
	RootName = "root"

	accessAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	secretAlphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
)

// Account is a stored S3 credential.
type Account struct {
	Id              string `db:"id" json:"id"`
	Owner           string `db:"owner" json:"owner"`
	OwnerCollection string `db:"ownerCollection" json:"ownerCollection"`
	Name            string `db:"name" json:"name"`
	Access          string `db:"access" json:"accessKey"`
	Secret          string `db:"secret" json:"-"`
	Role            string `db:"role" json:"role"`
	Created         string `db:"created" json:"created"`
}

const accountColumns = `[[id]], [[owner]], [[ownerCollection]], [[name]], [[access]], [[secret]], [[role]], [[created]]::text AS [[created]]`

// Store keeps the S3 credentials in the app database and implements auth.IAMService.
type Store struct {
	app core.App
	// root is the root account (full access), kept in memory.
	root auth.Account
}

var _ auth.IAMService = (*Store)(nil)

// NewStore creates the credentials store.
func NewStore(app core.App) *Store {
	return &Store{app: app}
}

// SetRoot sets the root account served by the gateway.
func (s *Store) SetRoot(access, secret string) {
	s.root = auth.Account{Access: access, Secret: secret, Role: auth.RoleAdmin}
}

func (s *Store) encrypt(secret string) (string, error) {
	key := core.EncryptionKey(s.app)
	if key == "" {
		// no (valid) encryption key configured -> stored unencrypted
		return secretPlainPrefix + secret, nil
	}
	enc, err := security.Encrypt([]byte(secret), key)
	if err != nil {
		return "", err
	}
	return secretEncryptedPrefix + enc, nil
}

func (s *Store) decrypt(stored string) (string, error) {
	switch {
	case strings.HasPrefix(stored, secretPlainPrefix):
		return strings.TrimPrefix(stored, secretPlainPrefix), nil
	case strings.HasPrefix(stored, secretEncryptedPrefix):
		key := core.EncryptionKey(s.app)
		if key == "" {
			return "", errors.New("the S3 secret is encrypted but the encryption key is missing or invalid")
		}
		dec, err := security.Decrypt(strings.TrimPrefix(stored, secretEncryptedPrefix), key)
		if err != nil {
			return "", fmt.Errorf("failed to decrypt the S3 secret: %w", err)
		}
		return string(dec), nil
	default:
		return stored, nil
	}
}

// NewKeyPair generates a random access key id and secret key.
func NewKeyPair() (access, secret string) {
	return "BB" + security.RandomStringWithAlphabet(18, accessAlphabet), security.RandomStringWithAlphabet(40, secretAlphabet)
}

// Issue creates a new credential for a BosBase user (owner may be empty for
// credentials managed by superusers) and returns it with its plain secret,
// that can't be retrieved later.
func (s *Store) Issue(owner, ownerCollection, name string, role auth.Role) (*Account, string, error) {
	if !role.IsValid() {
		return nil, "", errors.New("invalid S3 role")
	}

	access, secret := NewKeyPair()
	stored, err := s.encrypt(secret)
	if err != nil {
		return nil, "", err
	}

	acc := &Account{}
	err = s.app.DB().NewQuery(fmt.Sprintf(`
		INSERT INTO {{%s}} ([[owner]], [[ownerCollection]], [[name]], [[access]], [[secret]], [[role]])
		VALUES ({:owner}, {:ownerCollection}, {:name}, {:access}, {:secret}, {:role})
		RETURNING %s`, accountsTable, accountColumns)).Bind(dbx.Params{
		"owner":           owner,
		"ownerCollection": ownerCollection,
		"name":            name,
		"access":          access,
		"secret":          stored,
		"role":            string(role),
	}).One(acc)
	if err != nil {
		return nil, "", err
	}

	return acc, secret, nil
}

// List returns the credentials of an owner ("" and all=true lists all of them).
func (s *Store) List(owner string, all bool) ([]*Account, error) {
	items := []*Account{}
	where, params := "[[owner]] = {:owner}", dbx.Params{"owner": owner}
	if all {
		where, params = "TRUE", dbx.Params{}
	}
	err := s.app.DB().NewQuery(fmt.Sprintf(
		"SELECT %s FROM {{%s}} WHERE %s ORDER BY [[created]] DESC", accountColumns, accountsTable, where,
	)).Bind(params).All(&items)
	return items, err
}

// Find returns a credential by id.
func (s *Store) Find(id string) (*Account, error) {
	acc := &Account{}
	err := s.app.DB().NewQuery(fmt.Sprintf(
		"SELECT %s FROM {{%s}} WHERE [[id]] = {:id}", accountColumns, accountsTable,
	)).Bind(dbx.Params{"id": id}).One(acc)
	return acc, err
}

// Delete removes a credential by id.
func (s *Store) Delete(id string) error {
	_, err := s.app.DB().NewQuery(fmt.Sprintf("DELETE FROM {{%s}} WHERE [[id]] = {:id}", accountsTable)).
		Bind(dbx.Params{"id": id}).Execute()
	return err
}

// DeleteByOwner removes all the credentials of a BosBase user.
func (s *Store) DeleteByOwner(owner string) error {
	if owner == "" {
		return nil
	}
	_, err := s.app.DB().NewQuery(fmt.Sprintf("DELETE FROM {{%s}} WHERE [[owner]] = {:owner}", accountsTable)).
		Bind(dbx.Params{"owner": owner}).Execute()
	return err
}

// LoadOrCreateRoot returns the persisted root credentials, creating them on first use.
func (s *Store) LoadOrCreateRoot() (access, secret string, err error) {
	acc := &Account{}
	err = s.app.DB().NewQuery(fmt.Sprintf(
		"SELECT %s FROM {{%s}} WHERE [[owner]] = '' AND [[name]] = {:name} LIMIT 1", accountColumns, accountsTable,
	)).Bind(dbx.Params{"name": RootName}).One(acc)
	if err == nil {
		secret, err = s.decrypt(acc.Secret)
		return acc.Access, secret, err
	}

	created, plain, err := s.Issue("", "", RootName, auth.RoleAdmin)
	if err != nil {
		return "", "", err
	}
	return created.Access, plain, nil
}

// -------------------------------------------------------------------
// auth.IAMService
// -------------------------------------------------------------------

// PrincipalPrefix prefixes the S3 identity (the owner of the buckets) of a BosBase user.
const PrincipalPrefix = "bb-"

// Principal returns the S3 identity of a BosBase user. The buckets are owned by this
// identity and not by an access key: all the keys of a user share the same buckets and
// revoking or rotating a key never orphans them.
func Principal(owner string) string { return PrincipalPrefix + owner }

func (s *Store) toAuthAccount(acc *Account) (auth.Account, error) {
	secret, err := s.decrypt(acc.Secret)
	if err != nil {
		return auth.Account{}, err
	}

	// the signature is verified with the secret of the presented key, the buckets are
	// owned by the identity of the user the key belongs to
	identity := acc.Access
	if acc.Owner != "" {
		identity = Principal(acc.Owner)
	}
	return auth.Account{Access: identity, Secret: secret, Role: auth.Role(acc.Role)}, nil
}

// CreateAccount implements auth.IAMService (used by the gateway admin API).
func (s *Store) CreateAccount(account auth.Account) error {
	if account.Access == s.root.Access {
		return auth.ErrUserExists
	}
	if !account.Role.IsValid() {
		return errors.New("invalid S3 role")
	}
	stored, err := s.encrypt(account.Secret)
	if err != nil {
		return err
	}
	_, err = s.app.DB().NewQuery(fmt.Sprintf(`
		INSERT INTO {{%s}} ([[owner]], [[ownerCollection]], [[name]], [[access]], [[secret]], [[role]])
		VALUES ('', '', {:name}, {:access}, {:secret}, {:role})`, accountsTable)).Bind(dbx.Params{
		"name":   account.Access,
		"access": account.Access,
		"secret": stored,
		"role":   string(account.Role),
	}).Execute()
	if err != nil && strings.Contains(err.Error(), "idx__s3_accounts_access") {
		return auth.ErrUserExists
	}
	return err
}

// GetUserAccount implements auth.IAMService.
func (s *Store) GetUserAccount(access string) (auth.Account, error) {
	if access != "" && access == s.root.Access {
		return s.root, nil
	}

	acc := &Account{}
	err := s.app.DB().NewQuery(fmt.Sprintf(
		"SELECT %s FROM {{%s}} WHERE [[access]] = {:access}", accountColumns, accountsTable,
	)).Bind(dbx.Params{"access": access}).One(acc)
	if err != nil {
		if isNoRows(err) {
			return auth.Account{}, auth.ErrNoSuchUser
		}
		return auth.Account{}, err
	}

	if !s.allowedAccount(acc) {
		return auth.Account{}, auth.ErrNoSuchUser
	}
	return s.toAuthAccount(acc)
}

func (s *Store) allowedAccount(acc *Account) bool {
	if !core.SuperuserOnly() {
		return true
	}
	if acc.OwnerCollection != core.CollectionNameSuperusers || acc.Owner == "" {
		return false
	}
	_, err := s.app.FindRecordById(core.CollectionNameSuperusers, acc.Owner)
	return err == nil
}

// ResolveAccounts implements auth.IAMService: it returns the access keys that don't exist.
func (s *Store) ResolveAccounts(accessKeyIDs []string) ([]string, error) {
	missing := []string{}
	for _, access := range accessKeyIDs {
		if strings.HasPrefix(access, PrincipalPrefix) {
			// the identity of a user (used by the ACL grants): it exists when the user has a key
			var n int
			if err := s.app.DB().NewQuery(fmt.Sprintf("SELECT COUNT(*) FROM {{%s}} WHERE [[owner]] = {:owner}", accountsTable)).
				Bind(dbx.Params{"owner": strings.TrimPrefix(access, PrincipalPrefix)}).Row(&n); err != nil {
				return nil, err
			}
			if n == 0 {
				missing = append(missing, access)
			}
			continue
		}
		if _, err := s.GetUserAccount(access); err != nil {
			if errors.Is(err, auth.ErrNoSuchUser) {
				missing = append(missing, access)
				continue
			}
			return nil, err
		}
	}
	return missing, nil
}

// UpdateUserAccount implements auth.IAMService.
func (s *Store) UpdateUserAccount(access string, props auth.MutableProps) error {
	if access == s.root.Access {
		return errors.New("the root account can't be modified")
	}
	if _, err := s.GetUserAccount(access); err != nil {
		return err
	}
	if props.Secret != nil {
		stored, err := s.encrypt(*props.Secret)
		if err != nil {
			return err
		}
		if _, err := s.app.DB().NewQuery(fmt.Sprintf("UPDATE {{%s}} SET [[secret]] = {:v} WHERE [[access]] = {:access}", accountsTable)).
			Bind(dbx.Params{"v": stored, "access": access}).Execute(); err != nil {
			return err
		}
	}
	if props.Role != "" {
		if _, err := s.app.DB().NewQuery(fmt.Sprintf("UPDATE {{%s}} SET [[role]] = {:v} WHERE [[access]] = {:access}", accountsTable)).
			Bind(dbx.Params{"v": string(props.Role), "access": access}).Execute(); err != nil {
			return err
		}
	}
	return nil
}

// DeleteUserAccount implements auth.IAMService.
func (s *Store) DeleteUserAccount(access string) error {
	if access == s.root.Access {
		return errors.New("the root account can't be deleted")
	}
	if _, err := s.GetUserAccount(access); err != nil {
		return err
	}
	_, err := s.app.DB().NewQuery(fmt.Sprintf("DELETE FROM {{%s}} WHERE [[access]] = {:access}", accountsTable)).
		Bind(dbx.Params{"access": access}).Execute()
	return err
}

// ListUserAccounts implements auth.IAMService.
func (s *Store) ListUserAccounts() ([]auth.Account, error) {
	items, err := s.List("", true)
	if err != nil {
		return nil, err
	}
	result := make([]auth.Account, 0, len(items))
	for _, item := range items {
		if !s.allowedAccount(item) {
			continue
		}
		acc, err := s.toAuthAccount(item)
		if err != nil {
			return nil, err
		}
		acc.Secret = ""
		result = append(result, acc)
	}
	return result, nil
}

// Shutdown implements auth.IAMService.
func (s *Store) Shutdown() error { return nil }

func isNoRows(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}
