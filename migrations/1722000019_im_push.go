package migrations

import (
	"fmt"

	"github.com/bosbase/bosbase-enterprise/core"
)

// Offline push of the instant messaging service (see imsvc/push.go):
//
//   - _im_push_devices: where to send a notification when a user is not connected: a browser / app push subscription
//     (Web Push, the public key material of the subscription) or a webhook (ntfy, Gotify, Bark, any bridge)
//   - _im_push_config:  the VAPID key pair that identifies the server to the push services (made on first use)
func init() {
	core.SystemMigrations.Add(&core.Migration{
		Up: func(txApp core.App) error {
			driver := core.BuilderDriverName(txApp.NonconcurrentDB())
			idExpr := core.RandomIDExpr(driver)
			created := core.TimestampColumnDefinition(driver, "created")
			for _, q := range []string{
				fmt.Sprintf(`
				CREATE TABLE IF NOT EXISTS {{_im_push_devices}} (
					[[id]]       TEXT PRIMARY KEY DEFAULT %s NOT NULL,
					[[user]]     TEXT NOT NULL,
					[[kind]]     TEXT NOT NULL,
					[[endpoint]] TEXT NOT NULL,
					[[p256dh]]   TEXT DEFAULT '' NOT NULL,
					[[auth]]     TEXT DEFAULT '' NOT NULL,
					[[secret]]   TEXT DEFAULT '' NOT NULL,
					[[format]]   TEXT DEFAULT 'json' NOT NULL,
					[[label]]    TEXT DEFAULT '' NOT NULL,
					[[preview]]  BOOLEAN DEFAULT TRUE NOT NULL,
					[[failures]] INTEGER DEFAULT 0 NOT NULL,
					[[lastOk]]   TIMESTAMPTZ NULL,
					%s
				);`, idExpr, created),
				`CREATE UNIQUE INDEX IF NOT EXISTS idx__im_push_devices_endpoint ON {{_im_push_devices}} ([[user]], [[endpoint]]);`,
				`CREATE TABLE IF NOT EXISTS {{_im_push_config}} ([[key]] TEXT PRIMARY KEY NOT NULL, [[value]] TEXT NOT NULL);`,
			} {
				if _, err := txApp.DB().NewQuery(q).Execute(); err != nil {
					return fmt.Errorf("push migration: %w", err)
				}
			}
			return nil
		},
		Down: func(txApp core.App) error { return nil },
	})
}
