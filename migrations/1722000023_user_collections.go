package migrations

import (
	"fmt"

	"github.com/bosbase/bosbase-enterprise/core"
)

// Private collections of the regular users (see apis/user_collections.go):
//
//   - _user_spaces:      the short prefix of a user (the tables of a user are <prefix><name>, which keeps them apart and
//     inside the 63 bytes of a PostgreSQL identifier)
//   - _user_collections: who owns which collection
func init() {
	core.SystemMigrations.Add(&core.Migration{
		Up: func(txApp core.App) error {
			driver := core.BuilderDriverName(txApp.NonconcurrentDB())
			created := core.TimestampColumnDefinition(driver, "created")
			for _, q := range []string{
				fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_user_spaces}} (
					[[user]]            TEXT PRIMARY KEY NOT NULL,
					[[ownerCollection]] TEXT DEFAULT 'users' NOT NULL,
					[[prefix]]          TEXT NOT NULL,
					%s
				);`, created),
				`CREATE UNIQUE INDEX IF NOT EXISTS idx__user_spaces_prefix ON {{_user_spaces}} ([[prefix]]);`,
				fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_user_collections}} (
					[[collection]]      TEXT PRIMARY KEY NOT NULL,
					[[owner]]           TEXT NOT NULL,
					[[ownerCollection]] TEXT DEFAULT 'users' NOT NULL,
					[[name]]            TEXT NOT NULL,
					%s
				);`, created),
				`CREATE UNIQUE INDEX IF NOT EXISTS idx__user_collections_name ON {{_user_collections}} ([[owner]], [[name]]);`,
			} {
				if _, err := txApp.DB().NewQuery(q).Execute(); err != nil {
					return fmt.Errorf("user collections migration: %w", err)
				}
			}
			return nil
		},
		Down: func(txApp core.App) error { return nil },
	})
}
