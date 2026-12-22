package migrations

import (
	"fmt"

	"github.com/bosbase/bosbase-enterprise/core"
)

// The exclusion list of the built-in mail service (see mailsvc.ReservedMatcher): the address names a regular user
// can't take, so nobody can pose as the operator (admin@, support@, anything with "bosbase" ...). Superusers change
// the list with the API (/api/mail/reserved) or the MCP tool mail_reserved. The defaults are only added here once.
func init() {
	core.SystemMigrations.Add(&core.Migration{
		Up: func(txApp core.App) error {
			driver := core.BuilderDriverName(txApp.NonconcurrentDB())
			idExpr := core.RandomIDExpr(driver)
			created := core.TimestampColumnDefinition(driver, "created")
			if _, err := txApp.DB().NewQuery(fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_mail_reserved}} (
					[[id]]      TEXT PRIMARY KEY DEFAULT %s NOT NULL,
					[[pattern]] TEXT NOT NULL,
					[[note]]    TEXT DEFAULT '' NOT NULL,
					%s
				);
				CREATE UNIQUE INDEX IF NOT EXISTS idx__mail_reserved_pattern ON {{_mail_reserved}} ([[pattern]]);`, idExpr, created)).Execute(); err != nil {
				return fmt.Errorf("mail reserved migration: %w", err)
			}
			for _, p := range []string{
				"postmaster", "abuse", "hostmaster", "webmaster", "root", "admin", "administrator", "mailer-daemon", "noreply",
				"no-reply", "donotreply", "security", "support", "help", "helpdesk", "info", "contact", "billing", "sales",
				"service", "system", "staff", "team", "official", "ssl-admin", "www", "ftp", "mail", "news", "usenet", "uucp",
				"nobody", "daemon", "bin", "sys", "ceo", "cto", "cfo", "founder", "hr", "legal", "press", "marketing", "careers",
				"jobs", "privacy", "compliance", "payments", "finance", "*bosbase*",
			} {
				if _, err := txApp.DB().NewQuery(`INSERT INTO {{_mail_reserved}} ([[pattern]], [[note]]) VALUES ({:p}, 'default') ON CONFLICT DO NOTHING`).
					Bind(map[string]any{"p": p}).Execute(); err != nil {
					return fmt.Errorf("mail reserved defaults: %w", err)
				}
			}
			return nil
		},
		Down: func(txApp core.App) error { return nil },
	})
}
