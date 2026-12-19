package migrations

import (
	"fmt"

	"github.com/bosbase/bosbase-enterprise/core"
)

// _s3_public_rules: the read-only public access rules of the built-in S3 server.
//
// A rule makes the object (or the objects under a folder prefix) of a bucket readable by anybody
// without a key. bucketOwner is the owner of the bucket when the rule was created: the rule is ignored
// when the bucket is deleted and created again by somebody else.
func init() {
	core.SystemMigrations.Add(&core.Migration{
		Up: func(txApp core.App) error {
			driver := core.BuilderDriverName(txApp.NonconcurrentDB())
			idExpr := core.RandomIDExpr(driver)
			created := core.TimestampColumnDefinition(driver, "created")

			_, err := txApp.DB().NewQuery(fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_s3_public_rules}} (
					[[id]]          TEXT PRIMARY KEY DEFAULT %s NOT NULL,
					[[owner]]       TEXT DEFAULT '' NOT NULL,
					[[bucket]]      TEXT NOT NULL,
					[[bucketOwner]] TEXT DEFAULT '' NOT NULL,
					[[prefix]]      TEXT DEFAULT '' NOT NULL,
					%s
				);
				CREATE UNIQUE INDEX IF NOT EXISTS idx__s3_public_rules_target ON {{_s3_public_rules}} ([[bucket]], [[prefix]]);
				CREATE INDEX IF NOT EXISTS idx__s3_public_rules_owner ON {{_s3_public_rules}} ([[owner]]);`,
				idExpr, created)).Execute()
			return err
		},
		Down: func(txApp core.App) error {
			_, err := txApp.DB().NewQuery(`DROP TABLE IF EXISTS {{_s3_public_rules}}`).Execute()
			return err
		},
		ReapplyCondition: func(txApp core.App, runner *core.MigrationsRunner, fileName string) (bool, error) {
			return !txApp.HasTable("_s3_public_rules"), nil
		},
	})
}
