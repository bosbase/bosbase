package migrations

import (
	"fmt"

	"github.com/bosbase/bosbase-enterprise/core"
)

// Tables of the built-in mail service (see the mailsvc package):
//
//   - _mail_domains:   the domains the server sends and receives mail for (with their DKIM keys)
//   - _mail_addresses: the mailboxes, each owned by a BosBase user
//   - _mail_messages:  the received and sent messages of the mailboxes (the raw .eml files are on disk)
//   - _mail_queue:     the outgoing deliveries (retried until they succeed or fail permanently)
func init() {
	core.SystemMigrations.Add(&core.Migration{
		Up: func(txApp core.App) error {
			driver := core.BuilderDriverName(txApp.NonconcurrentDB())
			idExpr := core.RandomIDExpr(driver)
			created := core.TimestampColumnDefinition(driver, "created")

			statements := []string{
				fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_mail_domains}} (
					[[id]]          TEXT PRIMARY KEY DEFAULT %s NOT NULL,
					[[domain]]      TEXT NOT NULL,
					[[selector]]    TEXT DEFAULT 'bosbase' NOT NULL,
					[[dkimPrivate]] TEXT DEFAULT '' NOT NULL,
					[[dkimPublic]]  TEXT DEFAULT '' NOT NULL,
					[[enabled]]     BOOLEAN DEFAULT TRUE NOT NULL,
					%s
				);
				CREATE UNIQUE INDEX IF NOT EXISTS idx__mail_domains_domain ON {{_mail_domains}} ([[domain]]);`, idExpr, created),

				fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_mail_addresses}} (
					[[id]]              TEXT PRIMARY KEY DEFAULT %s NOT NULL,
					[[owner]]           TEXT NOT NULL,
					[[ownerCollection]] TEXT DEFAULT '' NOT NULL,
					[[address]]         TEXT NOT NULL,
					[[name]]            TEXT DEFAULT '' NOT NULL,
					%s
				);
				CREATE UNIQUE INDEX IF NOT EXISTS idx__mail_addresses_address ON {{_mail_addresses}} ([[address]]);
				CREATE INDEX IF NOT EXISTS idx__mail_addresses_owner ON {{_mail_addresses}} ([[owner]]);`, idExpr, created),

				fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_mail_messages}} (
					[[id]]             TEXT PRIMARY KEY DEFAULT %s NOT NULL,
					[[owner]]          TEXT NOT NULL,
					[[address]]        TEXT NOT NULL,
					[[folder]]         TEXT DEFAULT 'inbox' NOT NULL,
					[[direction]]      TEXT DEFAULT 'in' NOT NULL,
					[[messageId]]      TEXT DEFAULT '' NOT NULL,
					[[inReplyTo]]      TEXT DEFAULT '' NOT NULL,
					[[fromAddr]]       TEXT DEFAULT '' NOT NULL,
					[[fromName]]       TEXT DEFAULT '' NOT NULL,
					[[toAddrs]]        JSONB DEFAULT '[]'::jsonb NOT NULL,
					[[ccAddrs]]        JSONB DEFAULT '[]'::jsonb NOT NULL,
					[[subject]]        TEXT DEFAULT '' NOT NULL,
					[[snippet]]        TEXT DEFAULT '' NOT NULL,
					[[textBody]]       TEXT DEFAULT '' NOT NULL,
					[[htmlBody]]       TEXT DEFAULT '' NOT NULL,
					[[attachments]]    JSONB DEFAULT '[]'::jsonb NOT NULL,
					[[size]]           BIGINT DEFAULT 0 NOT NULL,
					[[rawPath]]        TEXT DEFAULT '' NOT NULL,
					[[read]]           BOOLEAN DEFAULT FALSE NOT NULL,
					[[starred]]        BOOLEAN DEFAULT FALSE NOT NULL,
					[[spf]]            TEXT DEFAULT '' NOT NULL,
					[[dkim]]           TEXT DEFAULT '' NOT NULL,
					[[dmarc]]          TEXT DEFAULT '' NOT NULL,
					[[date]]           TIMESTAMPTZ DEFAULT NOW() NOT NULL,
					%s
				);
				CREATE INDEX IF NOT EXISTS idx__mail_messages_box ON {{_mail_messages}} ([[owner]], [[address]], [[folder]], [[date]] DESC);
				CREATE INDEX IF NOT EXISTS idx__mail_messages_owner ON {{_mail_messages}} ([[owner]], [[date]] DESC);`, idExpr, created),

				fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_mail_queue}} (
					[[id]]          TEXT PRIMARY KEY DEFAULT %s NOT NULL,
					[[owner]]       TEXT DEFAULT '' NOT NULL,
					[[messageId]]   TEXT DEFAULT '' NOT NULL,
					[[sender]]      TEXT NOT NULL,
					[[recipient]]   TEXT NOT NULL,
					[[rawPath]]     TEXT NOT NULL,
					[[status]]      TEXT DEFAULT 'queued' NOT NULL,
					[[attempts]]    INTEGER DEFAULT 0 NOT NULL,
					[[nextAttempt]] TIMESTAMPTZ DEFAULT NOW() NOT NULL,
					[[lastError]]   TEXT DEFAULT '' NOT NULL,
					[[sentAt]]      TIMESTAMPTZ NULL,
					%s
				);
				CREATE INDEX IF NOT EXISTS idx__mail_queue_due ON {{_mail_queue}} ([[status]], [[nextAttempt]]);
				CREATE INDEX IF NOT EXISTS idx__mail_queue_owner ON {{_mail_queue}} ([[owner]], [[created]] DESC);`, idExpr, created),
			}

			for _, q := range statements {
				if _, err := txApp.DB().NewQuery(q).Execute(); err != nil {
					return err
				}
			}
			return nil
		},
		Down: func(txApp core.App) error {
			for _, t := range []string{"_mail_queue", "_mail_messages", "_mail_addresses", "_mail_domains"} {
				if _, err := txApp.DB().NewQuery("DROP TABLE IF EXISTS {{" + t + "}}").Execute(); err != nil {
					return err
				}
			}
			return nil
		},
		ReapplyCondition: func(txApp core.App, runner *core.MigrationsRunner, fileName string) (bool, error) {
			return !txApp.HasTable("_mail_messages"), nil
		},
	})
}
