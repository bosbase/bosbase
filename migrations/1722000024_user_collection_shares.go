package migrations

import (
	"fmt"

	"github.com/bosbase/bosbase-enterprise/core"
)

// The shares of the private collections of the users (see apis/user_collections_share.go): the owner of a table lets
// other users read it ("read") or read and write it ("write").
func init() {
	core.SystemMigrations.Add(&core.Migration{
		Up: func(txApp core.App) error {
			driver := core.BuilderDriverName(txApp.NonconcurrentDB())
			created := core.TimestampColumnDefinition(driver, "created")
			for _, q := range []string{
				fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_user_collection_shares}} (
					[[collection]]     TEXT NOT NULL,
					[[user]]           TEXT NOT NULL,
					[[userCollection]] TEXT DEFAULT 'users' NOT NULL,
					[[permission]]     TEXT DEFAULT 'read' NOT NULL,
					%s,
					PRIMARY KEY ([[collection]], [[user]])
				);`, created),
				`CREATE INDEX IF NOT EXISTS idx__user_collection_shares_user ON {{_user_collection_shares}} ([[user]]);`,
			} {
				if _, err := txApp.DB().NewQuery(q).Execute(); err != nil {
					return fmt.Errorf("user collection shares migration: %w", err)
				}
			}
			return nil
		},
		Down: func(txApp core.App) error { return nil },
	})
}
