package migrations

import (
	"fmt"

	"github.com/bosbase/bosbase-enterprise/core"
)

// Tables of the built-in instant messaging service (see the imsvc package):
//
//   - _im_conversations: direct chats (one per pair of users) and group chats, with the last message sequence number
//   - _im_members:       the members of a conversation and their state: role, delivered/read watermarks, mute, archive
//   - _im_messages:      the messages, numbered by a per-conversation sequence (seq)
//   - _im_reactions:     at most one emoji reaction per user and message
//   - _im_blocks:        the users blocked by a user
//   - _im_presence:      when a user was last connected
//   - _im_announcements: server wide announcements published by the superusers (with the users that read them)
//   - _im_e2ee_devices, _im_e2ee_prekeys: the public key bundles of the devices for the end to end encrypted chats
//     (the server stores public keys and relays ciphertext, it never sees a private key or a plaintext)
func init() {
	core.SystemMigrations.Add(&core.Migration{
		Up: func(txApp core.App) error {
			driver := core.BuilderDriverName(txApp.NonconcurrentDB())
			idExpr := core.RandomIDExpr(driver)
			created := core.TimestampColumnDefinition(driver, "created")

			statements := []string{
				// one global revision counter: every change of a message (new, edited, retracted, reaction) gets a new
				// value, so a client that was offline can ask for everything that changed since the last one it saw
				`CREATE SEQUENCE IF NOT EXISTS _im_rev_seq;`,

				fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_im_conversations}} (
					[[id]]          TEXT PRIMARY KEY DEFAULT %s NOT NULL,
					[[kind]]        TEXT DEFAULT 'direct' NOT NULL,
					[[directKey]]   TEXT NULL,
					[[name]]        TEXT DEFAULT '' NOT NULL,
					[[description]] TEXT DEFAULT '' NOT NULL,
					[[announcement]] TEXT DEFAULT '' NOT NULL,
					[[encrypted]]   BOOLEAN DEFAULT FALSE NOT NULL,
					[[createdBy]]   TEXT DEFAULT '' NOT NULL,
					[[lastSeq]]     BIGINT DEFAULT 0 NOT NULL,
					[[lastAt]]      TIMESTAMPTZ DEFAULT NOW() NOT NULL,
					%s
				);
				CREATE UNIQUE INDEX IF NOT EXISTS idx__im_conversations_direct ON {{_im_conversations}} ([[directKey]]) WHERE [[directKey]] IS NOT NULL;`, idExpr, created),

				`
				CREATE TABLE IF NOT EXISTS {{_im_members}} (
					[[conversation]] TEXT NOT NULL,
					[[user]]         TEXT NOT NULL,
					[[role]]         TEXT DEFAULT 'member' NOT NULL,
					[[since]]        BIGINT DEFAULT 0 NOT NULL,
					[[delivered]]    BIGINT DEFAULT 0 NOT NULL,
					[[read]]         BIGINT DEFAULT 0 NOT NULL,
					[[muted]]        BOOLEAN DEFAULT FALSE NOT NULL,
					[[archived]]     BOOLEAN DEFAULT FALSE NOT NULL,
					[[joined]]       TIMESTAMPTZ DEFAULT NOW() NOT NULL,
					PRIMARY KEY ([[conversation]], [[user]])
				);
				CREATE INDEX IF NOT EXISTS idx__im_members_user ON {{_im_members}} ([[user]]);`,

				fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_im_messages}} (
					[[id]]           TEXT PRIMARY KEY DEFAULT %s NOT NULL,
					[[conversation]] TEXT NOT NULL,
					[[seq]]          BIGINT NOT NULL,
					[[sender]]       TEXT NOT NULL,
					[[rev]]          BIGINT DEFAULT nextval('_im_rev_seq') NOT NULL,
					[[kind]]         TEXT DEFAULT 'text' NOT NULL,
					[[clientId]]     TEXT DEFAULT '' NOT NULL,
					[[body]]         TEXT DEFAULT '' NOT NULL,
					[[replyTo]]      TEXT DEFAULT '' NOT NULL,
					[[metadata]]     JSONB DEFAULT '{}'::jsonb NOT NULL,
					[[editedAt]]     TIMESTAMPTZ NULL,
					[[retractedAt]]  TIMESTAMPTZ NULL,
					%s
				);
				CREATE UNIQUE INDEX IF NOT EXISTS idx__im_messages_seq ON {{_im_messages}} ([[conversation]], [[seq]]);
				CREATE INDEX IF NOT EXISTS idx__im_messages_rev ON {{_im_messages}} ([[rev]]);
				CREATE UNIQUE INDEX IF NOT EXISTS idx__im_messages_client ON {{_im_messages}} ([[conversation]], [[sender]], [[clientId]]) WHERE [[clientId]] <> '';`, idExpr, created),

				`
				CREATE TABLE IF NOT EXISTS {{_im_reactions}} (
					[[message]] TEXT NOT NULL,
					[[user]]    TEXT NOT NULL,
					[[emoji]]   TEXT NOT NULL,
					PRIMARY KEY ([[message]], [[user]])
				);`,

				`
				CREATE TABLE IF NOT EXISTS {{_im_blocks}} (
					[[user]]    TEXT NOT NULL,
					[[blocked]] TEXT NOT NULL,
					PRIMARY KEY ([[user]], [[blocked]])
				);`,

				`
				CREATE TABLE IF NOT EXISTS {{_im_presence}} (
					[[user]]     TEXT PRIMARY KEY NOT NULL,
					[[lastSeen]] TIMESTAMPTZ DEFAULT NOW() NOT NULL
				);`,

				fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_im_announcements}} (
					[[id]]        TEXT PRIMARY KEY DEFAULT %s NOT NULL,
					[[title]]     TEXT DEFAULT '' NOT NULL,
					[[body]]      TEXT NOT NULL,
					[[level]]     TEXT DEFAULT 'info' NOT NULL,
					[[createdBy]] TEXT DEFAULT '' NOT NULL,
					[[expiresAt]] TIMESTAMPTZ NULL,
					%s
				);
				CREATE INDEX IF NOT EXISTS idx__im_announcements_created ON {{_im_announcements}} ([[created]] DESC);`, idExpr, created),

				// public key bundles for the end to end encrypted chats: opaque base64 values, the clients verify them
				fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_im_e2ee_devices}} (
					[[user]]             TEXT NOT NULL,
					[[device]]           INTEGER NOT NULL,
					[[identityKey]]      TEXT NOT NULL,
					[[signedPreKeyId]]   INTEGER NOT NULL,
					[[signedPreKey]]     TEXT NOT NULL,
					[[signedPreKeySig]]  TEXT NOT NULL,
					[[extra]]            JSONB DEFAULT '{}'::jsonb NOT NULL,
					[[identityChanged]]  TIMESTAMPTZ NULL,
					[[updated]]          TIMESTAMPTZ DEFAULT NOW() NOT NULL,
					%s,
					PRIMARY KEY ([[user]], [[device]])
				);`, created),

				fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_im_e2ee_prekeys}} (
					[[id]]     TEXT PRIMARY KEY DEFAULT %s NOT NULL,
					[[user]]   TEXT NOT NULL,
					[[device]] INTEGER NOT NULL,
					[[keyId]]  INTEGER NOT NULL,
					[[key]]    TEXT NOT NULL
				);
				CREATE UNIQUE INDEX IF NOT EXISTS idx__im_e2ee_prekeys_key ON {{_im_e2ee_prekeys}} ([[user]], [[device]], [[keyId]]);`, idExpr),

				`
				CREATE TABLE IF NOT EXISTS {{_im_announcement_reads}} (
					[[announcement]] TEXT NOT NULL,
					[[user]]         TEXT NOT NULL,
					PRIMARY KEY ([[announcement]], [[user]])
				);
				CREATE INDEX IF NOT EXISTS idx__im_announcement_reads_user ON {{_im_announcement_reads}} ([[user]]);`,
			}

			for _, q := range statements {
				if _, err := txApp.DB().NewQuery(q).Execute(); err != nil {
					return err
				}
			}
			return nil
		},
		Down: func(txApp core.App) error {
			for _, t := range []string{"_im_e2ee_prekeys", "_im_e2ee_devices", "_im_announcement_reads", "_im_announcements", "_im_presence", "_im_blocks", "_im_reactions", "_im_messages", "_im_members", "_im_conversations"} {
				if _, err := txApp.DB().NewQuery("DROP TABLE IF EXISTS {{" + t + "}}").Execute(); err != nil {
					return err
				}
			}
			_, err := txApp.DB().NewQuery("DROP SEQUENCE IF EXISTS _im_rev_seq").Execute()
			return err
		},
		ReapplyCondition: func(txApp core.App, runner *core.MigrationsRunner, fileName string) (bool, error) {
			return !txApp.HasTable("_im_messages"), nil
		},
	})
}
