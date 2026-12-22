package migrations

import (
	"fmt"

	"github.com/bosbase/bosbase-enterprise/core"
)

// Single sign-on for external applications (see apis/sso.go):
//
//   - _sso_apps:  an external application allowed to sign its own users in to BosBase: an API key (only its hash is
//     stored) for the server to server exchange and / or a JWKS URL or a shared secret to verify the JWTs it issues
//   - _sso_links: the link between a user of an application (its own user id) and the BosBase user
//   - _user_api_keys: personal API keys (only the hash is stored) that act as their user (apis/user_api_keys.go)
func init() {
	core.SystemMigrations.Add(&core.Migration{
		Up: func(txApp core.App) error {
			driver := core.BuilderDriverName(txApp.NonconcurrentDB())
			idExpr := core.RandomIDExpr(driver)
			created := core.TimestampColumnDefinition(driver, "created")
			for _, q := range []string{
				fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_sso_apps}} (
					[[id]]           TEXT PRIMARY KEY DEFAULT %s NOT NULL,
					[[name]]         TEXT NOT NULL,
					[[collection]]   TEXT DEFAULT 'users' NOT NULL,
					[[keyHash]]      TEXT DEFAULT '' NOT NULL,
					[[keyPrefix]]    TEXT DEFAULT '' NOT NULL,
					[[jwksUrl]]      TEXT DEFAULT '' NOT NULL,
					[[hmacSecret]]   TEXT DEFAULT '' NOT NULL,
					[[issuer]]       TEXT DEFAULT '' NOT NULL,
					[[audience]]     TEXT DEFAULT '' NOT NULL,
					[[allowCreate]]  BOOLEAN DEFAULT TRUE NOT NULL,
					[[linkExisting]] BOOLEAN DEFAULT FALSE NOT NULL,
					[[trustEmail]]   BOOLEAN DEFAULT FALSE NOT NULL,
					[[tokenSeconds]] INTEGER DEFAULT 3600 NOT NULL,
					[[enabled]]      BOOLEAN DEFAULT TRUE NOT NULL,
					[[lastUsed]]     TIMESTAMPTZ NULL,
					%s
				);`, idExpr, created),
				`CREATE UNIQUE INDEX IF NOT EXISTS idx__sso_apps_name ON {{_sso_apps}} ([[name]]);`,
				`CREATE INDEX IF NOT EXISTS idx__sso_apps_key ON {{_sso_apps}} ([[keyHash]]) WHERE [[keyHash]] <> '';`,
				fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_sso_links}} (
					[[id]]         TEXT PRIMARY KEY DEFAULT %s NOT NULL,
					[[app]]        TEXT NOT NULL,
					[[externalId]] TEXT NOT NULL,
					[[collection]] TEXT NOT NULL,
					[[user]]       TEXT NOT NULL,
					%s
				);`, idExpr, created),
				`CREATE UNIQUE INDEX IF NOT EXISTS idx__sso_links_ext ON {{_sso_links}} ([[app]], [[externalId]]);`,
				`CREATE INDEX IF NOT EXISTS idx__sso_links_user ON {{_sso_links}} ([[user]]);`,
				fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_user_api_keys}} (
					[[id]]         TEXT PRIMARY KEY DEFAULT %s NOT NULL,
					[[user]]       TEXT NOT NULL,
					[[collection]] TEXT NOT NULL,
					[[name]]       TEXT NOT NULL,
					[[keyHash]]    TEXT NOT NULL,
					[[keyPrefix]]  TEXT NOT NULL,
					[[createdBy]]  TEXT DEFAULT '' NOT NULL,
					[[expires]]    TIMESTAMPTZ NULL,
					[[lastUsed]]   TIMESTAMPTZ NULL,
					%s
				);`, idExpr, created),
				`CREATE UNIQUE INDEX IF NOT EXISTS idx__user_api_keys_hash ON {{_user_api_keys}} ([[keyHash]]);`,
				`CREATE INDEX IF NOT EXISTS idx__user_api_keys_user ON {{_user_api_keys}} ([[user]]);`,
			} {
				if _, err := txApp.DB().NewQuery(q).Execute(); err != nil {
					return fmt.Errorf("sso migration: %w", err)
				}
			}
			return nil
		},
		Down: func(txApp core.App) error { return nil },
	})
}
