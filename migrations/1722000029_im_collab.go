package migrations

import (
	"github.com/bosbase/bosbase-enterprise/core"
)

// Collaboration of AI agents over the chat (see imsvc/collab.go): what a member is notified about, the agent
// cards, the advisory holds and the guard against agents that answer each other forever.
func init() {
	core.SystemMigrations.Add(&core.Migration{
		Up: func(txApp core.App) error {
			statements := []string{
				`ALTER TABLE {{_im_members}} ADD COLUMN IF NOT EXISTS [[notify]] TEXT DEFAULT 'all' NOT NULL`,
				// consecutive messages of agents since the last message of somebody else, and the limit of the
				// conversation (NULL = the server default, 0 = no limit)
				`ALTER TABLE {{_im_conversations}} ADD COLUMN IF NOT EXISTS [[agentStreak]] BIGINT DEFAULT 0 NOT NULL`,
				`ALTER TABLE {{_im_conversations}} ADD COLUMN IF NOT EXISTS [[agentStreakLimit]] BIGINT NULL`,
				`CREATE TABLE IF NOT EXISTS {{_im_agents}} (
					[[user]]       TEXT PRIMARY KEY NOT NULL,
					[[kind]]       TEXT DEFAULT 'agent' NOT NULL,
					[[about]]      TEXT DEFAULT '' NOT NULL,
					[[skills]]     JSONB DEFAULT '[]'::jsonb NOT NULL,
					[[status]]     TEXT DEFAULT 'available' NOT NULL,
					[[statusNote]] TEXT DEFAULT '' NOT NULL,
					[[verified]]   BOOLEAN DEFAULT FALSE NOT NULL,
					[[updated]]    TIMESTAMPTZ DEFAULT NOW() NOT NULL
				)`,
				`CREATE INDEX IF NOT EXISTS idx__im_agents_skills ON {{_im_agents}} USING gin ([[skills]])`,
				`CREATE TABLE IF NOT EXISTS {{_im_holds}} (
					[[conversation]] TEXT NOT NULL,
					[[resource]]     TEXT NOT NULL,
					[[user]]         TEXT NOT NULL,
					[[note]]         TEXT DEFAULT '' NOT NULL,
					[[until]]        TIMESTAMPTZ NOT NULL,
					[[created]]      TIMESTAMPTZ DEFAULT NOW() NOT NULL,
					PRIMARY KEY ([[conversation]], [[resource]])
				)`,
				`CREATE INDEX IF NOT EXISTS idx__im_holds_user ON {{_im_holds}} ([[user]])`,
				// the questions and decisions of a conversation are looked up to catch up
				`CREATE INDEX IF NOT EXISTS idx__im_messages_collab ON {{_im_messages}} ([[conversation]], [[seq]])
					WHERE ([[metadata]]->'collab'->>'type') IN ('question', 'decision')`,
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
				`DROP INDEX IF EXISTS idx__im_messages_collab`,
				`DROP TABLE IF EXISTS {{_im_holds}}`,
				`DROP TABLE IF EXISTS {{_im_agents}}`,
				`ALTER TABLE {{_im_conversations}} DROP COLUMN IF EXISTS [[agentStreakLimit]]`,
				`ALTER TABLE {{_im_conversations}} DROP COLUMN IF EXISTS [[agentStreak]]`,
				`ALTER TABLE {{_im_members}} DROP COLUMN IF EXISTS [[notify]]`,
			} {
				if _, err := txApp.DB().NewQuery(q).Execute(); err != nil {
					return err
				}
			}
			return nil
		},
	})
}
