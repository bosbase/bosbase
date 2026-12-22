package migrations

import (
	"fmt"

	"github.com/bosbase/bosbase-enterprise/core"
)

// Chat requests of the instant messaging service (see imsvc/request.go):
//
//   - _im_settings:      per user chat settings; chatApproval is true when strangers must send a chat request first,
//     false when anybody may start a chat; a user without a row follows IM_CHAT_APPROVAL_DEFAULT
//   - _im_chat_requests: a request of the sender to chat with the recipient (pending, declined or accepted)
func init() {
	core.SystemMigrations.Add(&core.Migration{
		Up: func(txApp core.App) error {
			driver := core.BuilderDriverName(txApp.NonconcurrentDB())
			idExpr := core.RandomIDExpr(driver)
			created := core.TimestampColumnDefinition(driver, "created")
			updated := core.TimestampColumnDefinition(driver, "updated")
			for _, q := range []string{
				`CREATE TABLE IF NOT EXISTS {{_im_settings}} (
					[[user]]         TEXT PRIMARY KEY NOT NULL,
					[[chatApproval]] BOOLEAN NOT NULL
				);`,
				fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_im_chat_requests}} (
					[[id]]        TEXT PRIMARY KEY DEFAULT %s NOT NULL,
					[[sender]]    TEXT NOT NULL,
					[[recipient]] TEXT NOT NULL,
					[[status]]    TEXT DEFAULT 'pending' NOT NULL,
					[[note]]      TEXT DEFAULT '' NOT NULL,
					%s,
					%s
				);`, idExpr, created, updated),
				`CREATE UNIQUE INDEX IF NOT EXISTS idx__im_chat_requests_pair ON {{_im_chat_requests}} ([[sender]], [[recipient]]);`,
				`CREATE INDEX IF NOT EXISTS idx__im_chat_requests_recipient ON {{_im_chat_requests}} ([[recipient]], [[status]]);`,
			} {
				if _, err := txApp.DB().NewQuery(q).Execute(); err != nil {
					return fmt.Errorf("chat requests migration: %w", err)
				}
			}
			return nil
		},
		Down: func(txApp core.App) error { return nil },
	})
}
