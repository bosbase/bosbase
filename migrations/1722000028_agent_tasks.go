package migrations

import (
	"fmt"

	"github.com/bosbase/bosbase-enterprise/core"
)

// Task queue of the agents (see imsvc/tasks.go): a task belongs to a conversation, is claimed by one of its members
// at a time and is finished once. Finished tasks move to the archive after a while, so the queue table stays small.
func init() {
	core.SystemMigrations.Add(&core.Migration{
		Up: func(txApp core.App) error {
			idExpr := core.RandomIDExpr(core.BuilderDriverName(txApp.NonconcurrentDB()))
			statements := []string{
				fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_agent_tasks}} (
					[[id]]              TEXT PRIMARY KEY DEFAULT %s NOT NULL,
					[[conversation]]    TEXT NOT NULL,
					[[poster]]          TEXT NOT NULL,
					[[clientId]]        TEXT DEFAULT '' NOT NULL,
					[[skill]]           TEXT NOT NULL,
					[[title]]           TEXT NOT NULL,
					[[key]]             TEXT DEFAULT '' NOT NULL,
					[[serialKey]]       TEXT DEFAULT '' NOT NULL,
					[[parent]]          TEXT DEFAULT '' NOT NULL,
					[[state]]           TEXT DEFAULT 'submitted' NOT NULL,
					[[waiting]]         TEXT DEFAULT '' NOT NULL,
					[[priority]]        INTEGER DEFAULT 0 NOT NULL,
					[[input]]           JSONB DEFAULT '{}'::jsonb NOT NULL,
					[[progress]]        JSONB NULL,
					[[result]]          JSONB NULL,
					[[question]]        TEXT DEFAULT '' NOT NULL,
					[[answer]]          JSONB NULL,
					[[error]]           TEXT DEFAULT '' NOT NULL,
					[[quiet]]           BOOLEAN DEFAULT FALSE NOT NULL,
					[[worker]]          TEXT DEFAULT '' NOT NULL,
					[[claim]]           TEXT DEFAULT '' NOT NULL,
					[[attempt]]         INTEGER DEFAULT 0 NOT NULL,
					[[maxAttempts]]     INTEGER DEFAULT 5 NOT NULL,
					[[leaseSeconds]]    INTEGER DEFAULT 60 NOT NULL,
					[[retrySeconds]]    INTEGER DEFAULT 5 NOT NULL,
					[[runAt]]           TIMESTAMPTZ DEFAULT NOW() NOT NULL,
					[[leaseUntil]]      TIMESTAMPTZ NULL,
					[[deadline]]        TIMESTAMPTZ NULL,
					[[created]]         TIMESTAMPTZ DEFAULT NOW() NOT NULL,
					[[updated]]         TIMESTAMPTZ DEFAULT NOW() NOT NULL,
					[[finished]]        TIMESTAMPTZ NULL
				)`, idExpr),
				// the claim takes the first of the queued tasks of a skill: only the queued rows are indexed
				`CREATE INDEX IF NOT EXISTS idx__agent_tasks_queue ON {{_agent_tasks}} ([[skill]], [[priority]] DESC, [[runAt]], [[id]]) WHERE [[state]] = 'submitted'`,
				`CREATE INDEX IF NOT EXISTS idx__agent_tasks_lease ON {{_agent_tasks}} ([[leaseUntil]]) WHERE [[state]] = 'working'`,
				`CREATE INDEX IF NOT EXISTS idx__agent_tasks_worker ON {{_agent_tasks}} ([[worker]]) WHERE [[state]] = 'working'`,
				// one running task per serial key, whoever claims at the same time
				`CREATE UNIQUE INDEX IF NOT EXISTS idx__agent_tasks_serial ON {{_agent_tasks}} ([[conversation]], [[serialKey]]) WHERE [[state]] = 'working' AND [[serialKey]] <> ''`,
				`CREATE UNIQUE INDEX IF NOT EXISTS idx__agent_tasks_client ON {{_agent_tasks}} ([[conversation]], [[poster]], [[clientId]]) WHERE [[clientId]] <> ''`,
				`CREATE INDEX IF NOT EXISTS idx__agent_tasks_conversation ON {{_agent_tasks}} ([[conversation]], [[state]], [[created]])`,
				`CREATE INDEX IF NOT EXISTS idx__agent_tasks_parent ON {{_agent_tasks}} ([[parent]]) WHERE [[parent]] <> ''`,
				`CREATE INDEX IF NOT EXISTS idx__agent_tasks_finished ON {{_agent_tasks}} ([[finished]]) WHERE [[finished]] IS NOT NULL`,
				`CREATE TABLE IF NOT EXISTS {{_agent_tasks_archive}} (LIKE {{_agent_tasks}} INCLUDING DEFAULTS)`,
				`CREATE UNIQUE INDEX IF NOT EXISTS idx__agent_tasks_archive_id ON {{_agent_tasks_archive}} ([[id]])`,
				`CREATE INDEX IF NOT EXISTS idx__agent_tasks_archive_finished ON {{_agent_tasks_archive}} ([[finished]])`,
			}
			for _, q := range statements {
				if _, err := txApp.DB().NewQuery(q).Execute(); err != nil {
					return err
				}
			}
			return nil
		},
		Down: func(txApp core.App) error {
			for _, t := range []string{"_agent_tasks_archive", "_agent_tasks"} {
				if _, err := txApp.DB().NewQuery("DROP TABLE IF EXISTS {{" + t + "}}").Execute(); err != nil {
					return err
				}
			}
			return nil
		},
		ReapplyCondition: func(txApp core.App, runner *core.MigrationsRunner, fileName string) (bool, error) {
			return !txApp.HasTable("_agent_tasks"), nil
		},
	})
}
