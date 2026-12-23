package migrations

import (
	"github.com/bosbase/bosbase-enterprise/core"
)

// _im_conversations.memberCount: counting the members of a channel with thousands of subscribers for every
// conversation a client lists is too slow. Triggers keep it, so no writer of _im_members can forget it.
func init() {
	core.SystemMigrations.Add(&core.Migration{
		Up: func(txApp core.App) error {
			statements := []string{
				`ALTER TABLE {{_im_conversations}} ADD COLUMN IF NOT EXISTS [[memberCount]] BIGINT DEFAULT 0 NOT NULL`,
				`CREATE OR REPLACE FUNCTION _im_count_members() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN
					-- lock the conversations in a fixed order: a statement can touch many of them
					PERFORM 1 FROM "_im_conversations" WHERE "id" IN (SELECT "conversation" FROM changed) ORDER BY "id" FOR NO KEY UPDATE;
					UPDATE "_im_conversations" c SET "memberCount" = c."memberCount" + CASE TG_OP WHEN 'INSERT' THEN d.n ELSE -d.n END
						FROM (SELECT "conversation", COUNT(*) AS n FROM changed GROUP BY "conversation") d WHERE c."id" = d."conversation";
					RETURN NULL;
				END $$`,
				`DROP TRIGGER IF EXISTS _im_members_added ON {{_im_members}}`,
				`CREATE TRIGGER _im_members_added AFTER INSERT ON {{_im_members}}
					REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION _im_count_members()`,
				`DROP TRIGGER IF EXISTS _im_members_removed ON {{_im_members}}`,
				`CREATE TRIGGER _im_members_removed AFTER DELETE ON {{_im_members}}
					REFERENCING OLD TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION _im_count_members()`,
				`UPDATE {{_im_conversations}} c SET [[memberCount]] = d.n
					FROM (SELECT [[conversation]], COUNT(*) AS n FROM {{_im_members}} GROUP BY [[conversation]]) d WHERE c.[[id]] = d.[[conversation]]`,
			}
			for _, q := range statements {
				if _, err := txApp.DB().NewQuery(q).Execute(); err != nil {
					return err
				}
			}
			return nil
		},
		Down: func(txApp core.App) error {
			for _, q := range []string{
				`DROP TRIGGER IF EXISTS _im_members_added ON {{_im_members}}`,
				`DROP TRIGGER IF EXISTS _im_members_removed ON {{_im_members}}`,
				`DROP FUNCTION IF EXISTS _im_count_members()`,
				`ALTER TABLE {{_im_conversations}} DROP COLUMN IF EXISTS [[memberCount]]`,
			} {
				if _, err := txApp.DB().NewQuery(q).Execute(); err != nil {
					return err
				}
			}
			return nil
		},
	})
}
