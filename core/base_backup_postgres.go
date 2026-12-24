package core

// The data of the application is stored in PostgreSQL and not in the data
// directory, therefore the backups include a dump of the database that is made
// and loaded with the PostgreSQL client tools (pg_dump and psql).

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// backupDatabaseDumpName is the name of the database dump inside a backup archive.
const backupDatabaseDumpName = "database.sql"

// postgresToolEnv returns the libpq environment variables of the application
// database, so that the password doesn't appear in the process arguments.
func postgresToolEnv() ([]string, error) {
	dsn := strings.TrimSpace(os.Getenv("SASSPB_POSTGRES_URL"))
	if dsn == "" {
		return nil, errors.New("missing SASSPB_POSTGRES_URL environment variable")
	}

	config, err := pgconn.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("failed to parse the database url: %w", err)
	}

	env := append(os.Environ(),
		"PGHOST="+config.Host,
		"PGPORT="+strconv.Itoa(int(config.Port)),
		"PGUSER="+config.User,
		"PGPASSWORD="+config.Password,
		"PGDATABASE="+config.Database,
	)

	if parsed, err := url.Parse(dsn); err == nil && strings.HasPrefix(parsed.Scheme, "postgres") {
		for _, name := range []string{"sslmode", "sslrootcert", "sslcert", "sslkey"} {
			if value := parsed.Query().Get(name); value != "" {
				env = append(env, "PG"+strings.ToUpper(name)+"="+value)
			}
		}
	}

	return env, nil
}

func runPostgresTool(ctx context.Context, stdin io.Reader, name string, args ...string) error {
	env, err := postgresToolEnv()
	if err != nil {
		return err
	}

	path, err := exec.LookPath(name)
	if err != nil {
		return fmt.Errorf("%s is required to back up and restore the database (install the PostgreSQL client tools): %w", name, err)
	}

	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = env
	cmd.Stdin = stdin
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if len(message) > 2000 {
			message = message[len(message)-2000:]
		}
		return fmt.Errorf("%s failed: %w: %s", name, err, message)
	}

	return nil
}

func currentSchema(app App) (string, error) {
	var schema string
	if err := app.DB().NewQuery("SELECT current_schema()").Row(&schema); err != nil {
		return "", fmt.Errorf("failed to resolve the database schema: %w", err)
	}
	return schema, nil
}

// dumpDatabase writes the tables, views and data of the application schema to path.
func dumpDatabase(ctx context.Context, app App, path string) error {
	schema, err := currentSchema(app)
	if err != nil {
		return err
	}

	return runPostgresTool(ctx, nil, "pg_dump",
		"--format=plain",
		"--no-owner",
		"--no-privileges",
		"--schema="+`"`+strings.ReplaceAll(schema, `"`, `""`)+`"`,
		"--file="+path,
	)
}

// restoreDatabase replaces the application schema with the content of the dump.
//
// Everything is executed in a single transaction, so on failure the database
// remains as it was.
func restoreDatabase(ctx context.Context, app App, path string) error {
	schema, err := currentSchema(app)
	if err != nil {
		return err
	}

	dump, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dump.Close()

	reader, writer := io.Pipe()
	defer reader.Close()

	go func() {
		writer.CloseWithError(writeRestoreScript(writer, schema, dump))
	}()

	return runPostgresTool(ctx, reader, "psql",
		"--no-psqlrc",
		"--quiet",
		"--single-transaction",
		"--set=ON_ERROR_STOP=1",
		"--output="+os.DevNull,
		"--file=-",
	)
}

// dropSchemaObjects drops everything in a schema except what belongs to the
// extensions (the dump doesn't include them and therefore they must remain).
const dropSchemaObjects = `
SET lock_timeout = '60s';
DO $restore$
DECLARE
	commands text[];
	command text;
BEGIN
	SELECT array_agg(format(
		'DROP %%s IF EXISTS %%I.%%I CASCADE',
		CASE c.relkind WHEN 'v' THEN 'VIEW' WHEN 'm' THEN 'MATERIALIZED VIEW' WHEN 'S' THEN 'SEQUENCE' WHEN 'f' THEN 'FOREIGN TABLE' ELSE 'TABLE' END,
		n.nspname, c.relname
	) ORDER BY c.relkind DESC)
	INTO commands
	FROM pg_class c
	JOIN pg_namespace n ON n.oid = c.relnamespace
	WHERE n.nspname = %[1]s AND c.relkind IN ('r', 'p', 'v', 'm', 'S', 'f')
		AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.objid = c.oid AND d.deptype = 'e');

	FOREACH command IN ARRAY COALESCE(commands, '{}') LOOP
		EXECUTE command;
	END LOOP;

	SELECT array_agg(format('DROP ROUTINE IF EXISTS %%s CASCADE', p.oid::regprocedure))
	INTO commands
	FROM pg_proc p
	JOIN pg_namespace n ON n.oid = p.pronamespace
	WHERE n.nspname = %[1]s
		AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.objid = p.oid AND d.deptype = 'e');

	FOREACH command IN ARRAY COALESCE(commands, '{}') LOOP
		EXECUTE command;
	END LOOP;

	SELECT array_agg(format('DROP TYPE IF EXISTS %%s CASCADE', t.oid::regtype))
	INTO commands
	FROM pg_type t
	JOIN pg_namespace n ON n.oid = t.typnamespace
	WHERE n.nspname = %[1]s AND t.typtype IN ('e', 'd')
		AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.objid = t.oid AND d.deptype = 'e');

	FOREACH command IN ARRAY COALESCE(commands, '{}') LOOP
		EXECUTE command;
	END LOOP;
END
$restore$;
`

func writeRestoreScript(w io.Writer, schema string, dump io.Reader) error {
	literal := "'" + strings.ReplaceAll(schema, "'", "''") + "'"

	if _, err := fmt.Fprintf(w, dropSchemaObjects, literal); err != nil {
		return err
	}

	// the schema itself is kept, therefore its creation statement is skipped
	// (it can appear only before the first table of the dump)
	reader := bufio.NewReader(dump)
	for {
		line, err := reader.ReadString('\n')
		if strings.HasPrefix(line, "CREATE TABLE ") {
			if _, err := io.WriteString(w, line); err != nil {
				return err
			}
			break
		}
		if !strings.HasPrefix(line, "CREATE SCHEMA ") {
			if _, err := io.WriteString(w, line); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}

	_, err := io.Copy(w, reader)
	return err
}
