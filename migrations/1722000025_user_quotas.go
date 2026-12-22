package migrations

import (
	"fmt"

	"github.com/bosbase/bosbase-enterprise/core"
)

// The limits of the private collections of the users that a superuser sets (see apis/user_collections_limits.go): a row
// for a user, or the row "*" for every user without a row of their own. A NULL column inherits the next level (the
// general row, then the environment variables); -1 means unlimited.
func init() {
	core.SystemMigrations.Add(&core.Migration{
		Up: func(txApp core.App) error {
			driver := core.BuilderDriverName(txApp.NonconcurrentDB())
			updated := core.TimestampColumnDefinition(driver, "updated")
			if _, err := txApp.DB().NewQuery(fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_user_quotas}} (
					[[user]]           TEXT PRIMARY KEY NOT NULL,
					[[storageMB]]      INTEGER NULL,
					[[maxRecords]]     INTEGER NULL,
					[[maxCollections]] INTEGER NULL,
					[[maxFields]]      INTEGER NULL,
					[[maxShares]]      INTEGER NULL,
					[[note]]           TEXT DEFAULT '' NOT NULL,
					%s
				);`, updated)).Execute(); err != nil {
				return fmt.Errorf("user quotas migration: %w", err)
			}
			return nil
		},
		Down: func(txApp core.App) error { return nil },
	})
}
