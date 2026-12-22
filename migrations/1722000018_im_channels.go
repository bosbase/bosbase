package migrations

import (
	"fmt"

	"github.com/bosbase/bosbase-enterprise/core"
)

// Channels (publish / subscribe topics) are conversations of the instant messaging service where only the owner and
// the admins publish and everybody else subscribes (see imsvc/channel.go). The conversation gets:
//
//   - channel:    true for a channel (its messages, history, sync, unread counts and receipts are those of a conversation)
//   - slug:       a unique readable name, used to find and share the channel
//   - public:     a public channel can be found and joined by anybody, a private one needs the invite code
//   - inviteCode: the secret code that lets a user join a private channel
//   - feedOwner:  the user whose personal feed the channel is (every user has at most one feed)
func init() {
	core.SystemMigrations.Add(&core.Migration{
		Up: func(txApp core.App) error {
			for _, q := range []string{
				`ALTER TABLE {{_im_conversations}} ADD COLUMN IF NOT EXISTS [[channel]] BOOLEAN DEFAULT FALSE NOT NULL;`,
				`ALTER TABLE {{_im_conversations}} ADD COLUMN IF NOT EXISTS [[slug]] TEXT NULL;`,
				`ALTER TABLE {{_im_conversations}} ADD COLUMN IF NOT EXISTS [[public]] BOOLEAN DEFAULT FALSE NOT NULL;`,
				`ALTER TABLE {{_im_conversations}} ADD COLUMN IF NOT EXISTS [[inviteCode]] TEXT NULL;`,
				`ALTER TABLE {{_im_conversations}} ADD COLUMN IF NOT EXISTS [[feedOwner]] TEXT NULL;`,
				`CREATE UNIQUE INDEX IF NOT EXISTS idx_im_conversations_slug ON {{_im_conversations}} ([[slug]]) WHERE [[slug]] IS NOT NULL;`,
				`CREATE UNIQUE INDEX IF NOT EXISTS idx_im_conversations_feed ON {{_im_conversations}} ([[feedOwner]]) WHERE [[feedOwner]] IS NOT NULL;`,
				`CREATE UNIQUE INDEX IF NOT EXISTS idx_im_conversations_invite ON {{_im_conversations}} ([[inviteCode]]) WHERE [[inviteCode]] IS NOT NULL;`,
				`CREATE INDEX IF NOT EXISTS idx_im_conversations_public ON {{_im_conversations}} ([[public]], [[lastAt]] DESC) WHERE [[channel]];`,
				`CREATE INDEX IF NOT EXISTS idx_im_conversations_owner ON {{_im_conversations}} ([[createdBy]]) WHERE [[channel]];`,
			} {
				if _, err := txApp.DB().NewQuery(q).Execute(); err != nil {
					return fmt.Errorf("channels migration: %w", err)
				}
			}
			return nil
		},
		Down: func(txApp core.App) error { return nil },
	})
}
