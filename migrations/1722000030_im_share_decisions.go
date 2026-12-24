package migrations

import (
	"github.com/bosbase/bosbase-enterprise/core"
)

// _im_conversations.shareDecisions: whether members who joined later see the earlier decisions of a group.
func init() {
	core.SystemMigrations.Add(&core.Migration{
		Up: func(txApp core.App) error {
			_, err := txApp.DB().NewQuery(`ALTER TABLE {{_im_conversations}} ADD COLUMN IF NOT EXISTS [[shareDecisions]] BOOLEAN DEFAULT FALSE NOT NULL`).Execute()
			return err
		},
		Down: func(txApp core.App) error {
			_, err := txApp.DB().NewQuery(`ALTER TABLE {{_im_conversations}} DROP COLUMN IF EXISTS [[shareDecisions]]`).Execute()
			return err
		},
	})
}
