package migrations

import (
	"fmt"

	"github.com/bosbase/bosbase-enterprise/core"
)

// _s3_accounts: the S3 credentials (access and secret keys) of the built-in S3 server.
//
// A credential belongs to a BosBase user (owner); an empty owner marks the
// credentials managed by superusers (eg. the generated root account).
// Secrets are stored encrypted when an encryption key is configured.
func init() {
	core.SystemMigrations.Add(&core.Migration{
		Up: func(txApp core.App) error {
			driver := core.BuilderDriverName(txApp.NonconcurrentDB())
			idExpr := core.RandomIDExpr(driver)
			created := core.TimestampColumnDefinition(driver, "created")

			_, err := txApp.DB().NewQuery(fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_s3_accounts}} (
					[[id]]              TEXT PRIMARY KEY DEFAULT %s NOT NULL,
					[[owner]]           TEXT DEFAULT '' NOT NULL,
					[[ownerCollection]] TEXT DEFAULT '' NOT NULL,
					[[name]]            TEXT DEFAULT '' NOT NULL,
					[[access]]          TEXT NOT NULL,
					[[secret]]          TEXT NOT NULL,
					[[role]]            TEXT DEFAULT 'userplus' NOT NULL,
					%s
				);
				CREATE UNIQUE INDEX IF NOT EXISTS idx__s3_accounts_access ON {{_s3_accounts}} ([[access]]);
				CREATE INDEX IF NOT EXISTS idx__s3_accounts_owner ON {{_s3_accounts}} ([[owner]]);`,
				idExpr, created)).Execute()
			return err
		},
		Down: func(txApp core.App) error {
			_, err := txApp.DB().NewQuery(`DROP TABLE IF EXISTS {{_s3_accounts}}`).Execute()
			return err
		},
		ReapplyCondition: func(txApp core.App, runner *core.MigrationsRunner, fileName string) (bool, error) {
			return !txApp.HasTable("_s3_accounts"), nil
		},
	})
}
