package migrations

import (
	"fmt"

	"github.com/bosbase/bosbase-enterprise/core"
)

// Node sharing (docs/node-sync-protocol.md): pairing with other BosBase instances, publications of memory and the
// read-only (or locally editable) copies of the publications of the peers.
//
// Two triggers on _mcp_memories carry the guarantees that must hold for direct SQL writes too:
//   - node_sync_capture records the changed items of the published owners;
//   - node_sync_guard rejects local writes to a copy unless the subscription is editable.
func init() {
	core.SystemMigrations.Add(&core.Migration{
		Up: func(txApp core.App) error {
			statements := []string{
				`CREATE TABLE IF NOT EXISTS {{_node_identity}} (
					id TEXT PRIMARY KEY, public_key TEXT NOT NULL, private_key TEXT NOT NULL,
					created TIMESTAMPTZ DEFAULT now() NOT NULL)`,
				`CREATE TABLE IF NOT EXISTS {{_node_invites}} (
					id TEXT PRIMARY KEY, secret TEXT NOT NULL, expires TIMESTAMPTZ NOT NULL,
					used BOOLEAN DEFAULT FALSE NOT NULL, attempts INTEGER DEFAULT 0 NOT NULL,
					can_send BOOLEAN NOT NULL, can_receive BOOLEAN NOT NULL)`,
				`CREATE TABLE IF NOT EXISTS {{_node_peers}} (
					id TEXT PRIMARY KEY, alias TEXT NOT NULL UNIQUE, url TEXT NOT NULL, public_key TEXT NOT NULL,
					status TEXT NOT NULL, direction TEXT NOT NULL, code TEXT DEFAULT '' NOT NULL,
					can_send BOOLEAN NOT NULL, can_receive BOOLEAN NOT NULL,
					last_contact TIMESTAMPTZ NULL, created TIMESTAMPTZ DEFAULT now() NOT NULL)`,
				`CREATE TABLE IF NOT EXISTS {{_node_nonces}} (
					peer TEXT NOT NULL, nonce TEXT NOT NULL, created TIMESTAMPTZ DEFAULT now() NOT NULL,
					PRIMARY KEY (peer, nonce))`,
				`CREATE INDEX IF NOT EXISTS idx__node_nonces_created ON {{_node_nonces}} (created)`,
				`CREATE TABLE IF NOT EXISTS {{_node_publications}} (
					id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE, epoch TEXT NOT NULL, head BIGINT DEFAULT 0 NOT NULL,
					exclude JSONB DEFAULT '{}'::jsonb NOT NULL,
					created TIMESTAMPTZ DEFAULT now() NOT NULL)`,
				`CREATE TABLE IF NOT EXISTS {{_node_pub_resources}} (
					publication TEXT NOT NULL REFERENCES {{_node_publications}} (id) ON DELETE CASCADE,
					owner TEXT NOT NULL, PRIMARY KEY (publication, owner))`,
				`CREATE INDEX IF NOT EXISTS idx__node_pub_resources_owner ON {{_node_pub_resources}} (owner)`,
				`CREATE TABLE IF NOT EXISTS {{_node_pub_peers}} (
					publication TEXT NOT NULL REFERENCES {{_node_publications}} (id) ON DELETE CASCADE,
					peer TEXT NOT NULL, PRIMARY KEY (publication, peer))`,
				// the positions handed out to subscribers: a restore from a backup loses them, which forces a resync
				`CREATE TABLE IF NOT EXISTS {{_node_checkpoints}} (
					publication TEXT NOT NULL REFERENCES {{_node_publications}} (id) ON DELETE CASCADE,
					seq BIGINT NOT NULL, stamp TEXT NOT NULL, PRIMARY KEY (publication, seq))`,
				`CREATE TABLE IF NOT EXISTS {{_node_dirty}} (
					n BIGSERIAL PRIMARY KEY, publication TEXT NOT NULL, item TEXT NOT NULL)`,
				`CREATE INDEX IF NOT EXISTS idx__node_dirty_pub ON {{_node_dirty}} (publication)`,
				`CREATE TABLE IF NOT EXISTS {{_node_log}} (
					publication TEXT NOT NULL REFERENCES {{_node_publications}} (id) ON DELETE CASCADE,
					item TEXT NOT NULL, seq BIGINT NOT NULL, deleted BOOLEAN NOT NULL,
					PRIMARY KEY (publication, item))`,
				`CREATE INDEX IF NOT EXISTS idx__node_log_seq ON {{_node_log}} (publication, seq)`,
				`CREATE TABLE IF NOT EXISTS {{_node_subscriptions}} (
					id TEXT PRIMARY KEY, peer TEXT NOT NULL, publication TEXT NOT NULL, name TEXT NOT NULL,
					space TEXT NOT NULL, editable BOOLEAN DEFAULT FALSE NOT NULL, state TEXT NOT NULL,
					epoch TEXT DEFAULT '' NOT NULL, cursor BIGINT DEFAULT 0 NOT NULL, stamp TEXT DEFAULT '' NOT NULL,
					head BIGINT DEFAULT 0 NOT NULL, generation INTEGER DEFAULT 1 NOT NULL,
					resync BOOLEAN DEFAULT FALSE NOT NULL, batch_bytes INTEGER DEFAULT 262144 NOT NULL,
					failures INTEGER DEFAULT 0 NOT NULL, next_run TIMESTAMPTZ DEFAULT now() NOT NULL,
					last_sync TIMESTAMPTZ NULL, last_error TEXT DEFAULT '' NOT NULL,
					allow_deletes BOOLEAN DEFAULT FALSE NOT NULL,
					selected TEXT DEFAULT '' NOT NULL, schema_hash TEXT DEFAULT '' NOT NULL,
					created TIMESTAMPTZ DEFAULT now() NOT NULL, UNIQUE (peer, publication))`,
				`CREATE INDEX IF NOT EXISTS idx__node_subscriptions_space ON {{_node_subscriptions}} (space)`,
				`CREATE TABLE IF NOT EXISTS {{_node_copies}} (
					subscription TEXT NOT NULL REFERENCES {{_node_subscriptions}} (id) ON DELETE CASCADE,
					remote_id TEXT NOT NULL, kind TEXT DEFAULT '' NOT NULL, local_id TEXT NOT NULL, base JSONB NOT NULL,
					seen INTEGER NOT NULL, pending_delete BOOLEAN DEFAULT FALSE NOT NULL, conflict JSONB NULL,
					PRIMARY KEY (subscription, remote_id), UNIQUE (subscription, kind, local_id))`,
				`CREATE TABLE IF NOT EXISTS {{_node_copy_collections}} (
					subscription TEXT NOT NULL REFERENCES {{_node_subscriptions}} (id) ON DELETE CASCADE,
					remote_id TEXT NOT NULL, local_id TEXT NOT NULL UNIQUE, fields JSONB NOT NULL,
					PRIMARY KEY (subscription, remote_id))`,
				`CREATE TABLE IF NOT EXISTS {{_node_staging}} (
					subscription TEXT NOT NULL REFERENCES {{_node_subscriptions}} (id) ON DELETE CASCADE,
					remote_id TEXT NOT NULL, sha TEXT NOT NULL, size INTEGER NOT NULL, data BYTEA NOT NULL,
					PRIMARY KEY (subscription, remote_id))`,

				`CREATE OR REPLACE FUNCTION node_sync_capture() RETURNS trigger AS $$
				BEGIN
					IF TG_OP = 'UPDATE' THEN
						IF (OLD.owner, OLD.namespace, OLD.path, OLD.title, OLD.content, OLD.tags, OLD.metadata,
							OLD.properties, OLD.links, OLD.[[embeddingModel]])
							IS NOT DISTINCT FROM (NEW.owner, NEW.namespace, NEW.path, NEW.title, NEW.content, NEW.tags,
							NEW.metadata, NEW.properties, NEW.links, NEW.[[embeddingModel]])
							AND OLD.embedding::text IS NOT DISTINCT FROM NEW.embedding::text THEN
							RETURN NULL;
						END IF;
					END IF;
					IF TG_OP <> 'INSERT' THEN
						INSERT INTO _node_dirty (publication, item)
							SELECT publication, OLD.id FROM _node_pub_resources WHERE owner = OLD.owner;
					END IF;
					IF TG_OP <> 'DELETE' THEN
						INSERT INTO _node_dirty (publication, item)
							SELECT publication, NEW.id FROM _node_pub_resources WHERE owner = NEW.owner;
					END IF;
					RETURN NULL;
				END $$ LANGUAGE plpgsql`,

				`CREATE OR REPLACE FUNCTION node_sync_guard() RETURNS trigger AS $$
				DECLARE
					spaces TEXT[] := ARRAY[]::TEXT[];
				BEGIN
					IF current_setting('bosbase.node_sync', true) = 'on' THEN
						IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
						RETURN NEW;
					END IF;
					IF TG_OP = 'UPDATE' THEN
						IF (OLD.owner, OLD.namespace, OLD.path, OLD.title, OLD.content, OLD.tags, OLD.metadata,
							OLD.properties, OLD.links)
							IS NOT DISTINCT FROM (NEW.owner, NEW.namespace, NEW.path, NEW.title, NEW.content, NEW.tags,
							NEW.metadata, NEW.properties, NEW.links) THEN
							RETURN NEW;
						END IF;
					END IF;
					IF TG_OP <> 'INSERT' AND OLD.owner LIKE 'space:%' THEN
						spaces := spaces || substr(OLD.owner, 7);
					END IF;
					IF TG_OP <> 'DELETE' AND NEW.owner LIKE 'space:%' THEN
						spaces := spaces || substr(NEW.owner, 7);
					END IF;
					IF EXISTS (SELECT 1 FROM _node_subscriptions WHERE space = ANY(spaces) AND NOT editable) THEN
						RAISE EXCEPTION 'node_sync_read_only: this is a read-only copy from another node';
					END IF;
					IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
					RETURN NEW;
				END $$ LANGUAGE plpgsql`,

				// the two functions of the record tables: the capture one is attached to a published collection (argument:
				// collection id), the guard one to a copy collection (argument: subscription id)
				`CREATE OR REPLACE FUNCTION node_sync_capture_record() RETURNS trigger AS $$
				DECLARE
					rid TEXT;
				BEGIN
					IF TG_OP = 'UPDATE' THEN
						IF to_jsonb(OLD) = to_jsonb(NEW) THEN RETURN NULL; END IF;
					END IF;
					IF TG_OP <> 'INSERT' THEN
						rid := OLD.id;
						INSERT INTO _node_dirty (publication, item)
							SELECT publication, 'c:' || TG_ARGV[0] || ':' || rid FROM _node_pub_resources WHERE owner = 'collection:' || TG_ARGV[0];
					END IF;
					IF TG_OP <> 'DELETE' THEN
						IF TG_OP = 'INSERT' OR NEW.id IS DISTINCT FROM rid THEN
							INSERT INTO _node_dirty (publication, item)
								SELECT publication, 'c:' || TG_ARGV[0] || ':' || NEW.id FROM _node_pub_resources WHERE owner = 'collection:' || TG_ARGV[0];
						END IF;
					END IF;
					RETURN NULL;
				END $$ LANGUAGE plpgsql`,

				`CREATE OR REPLACE FUNCTION node_sync_guard_record() RETURNS trigger AS $$
				BEGIN
					IF current_setting('bosbase.node_sync', true) IS DISTINCT FROM 'on'
						AND EXISTS (SELECT 1 FROM _node_subscriptions WHERE id = TG_ARGV[0] AND NOT editable) THEN
						RAISE EXCEPTION 'node_sync_read_only: this is a read-only copy from another node';
					END IF;
					IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
					RETURN NEW;
				END $$ LANGUAGE plpgsql`,

				`DROP TRIGGER IF EXISTS node_sync_capture ON {{_mcp_memories}}`,
				`CREATE TRIGGER node_sync_capture AFTER INSERT OR UPDATE OR DELETE ON {{_mcp_memories}}
					FOR EACH ROW EXECUTE FUNCTION node_sync_capture()`,
				`DROP TRIGGER IF EXISTS node_sync_guard ON {{_mcp_memories}}`,
				`CREATE TRIGGER node_sync_guard BEFORE INSERT OR UPDATE OR DELETE ON {{_mcp_memories}}
					FOR EACH ROW EXECUTE FUNCTION node_sync_guard()`,
			}
			for _, q := range statements {
				if _, err := txApp.DB().NewQuery(q).Execute(); err != nil {
					return fmt.Errorf("node sync migration error: %w", err)
				}
			}
			return nil
		},
		Down: func(txApp core.App) error {
			statements := []string{
				`DROP TRIGGER IF EXISTS node_sync_capture ON {{_mcp_memories}}`,
				`DROP TRIGGER IF EXISTS node_sync_guard ON {{_mcp_memories}}`,
				`DROP FUNCTION IF EXISTS node_sync_capture()`,
				`DROP FUNCTION IF EXISTS node_sync_guard()`,
				`DROP FUNCTION IF EXISTS node_sync_capture_record() CASCADE`,
				`DROP FUNCTION IF EXISTS node_sync_guard_record() CASCADE`,
			}
			for _, t := range []string{
				"_node_staging", "_node_copy_collections", "_node_copies", "_node_subscriptions", "_node_log", "_node_checkpoints", "_node_dirty", "_node_pub_peers",
				"_node_pub_resources", "_node_publications", "_node_nonces", "_node_peers", "_node_invites", "_node_identity",
			} {
				statements = append(statements, "DROP TABLE IF EXISTS {{"+t+"}}")
			}
			for _, q := range statements {
				if _, err := txApp.DB().NewQuery(q).Execute(); err != nil {
					return err
				}
			}
			return nil
		},
	})
}
