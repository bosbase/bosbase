package migrations

import (
	"github.com/bosbase/bosbase-enterprise/core"
)

// Changes the existing geoPoint columns from json to jsonb, because the json
// type has no equality operator and therefore every relation filter on a
// collection with such column failed (SELECT DISTINCT).
//
// The geoPoint columns are recognized by their default value. The views that
// depend on their tables are dropped and then recreated.
func init() {
	core.SystemMigrations.Add(&core.Migration{
		Up: func(txApp core.App) error {
			_, err := txApp.DB().NewQuery(geoPointToJSONB).Execute()
			return err
		},
	})
}

const geoPointToJSONB = `
DO $$
DECLARE
	geo_columns text[][];
	view_names text[];
	view_defs text[];
	i int;
BEGIN
	SELECT array_agg(ARRAY[c.table_name::text, c.column_name::text])
	INTO geo_columns
	FROM information_schema.columns c
	JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name
	WHERE c.table_schema = current_schema()
		AND t.table_type = 'BASE TABLE'
		AND c.data_type = 'json'
		AND c.column_default = '''{"lon":0,"lat":0}''::json';

	IF geo_columns IS NULL THEN
		RETURN;
	END IF;

	-- the direct and indirect dependent views, a view comes after the views that it selects from
	WITH RECURSIVE deps AS (
		SELECT cl.oid, 0 AS depth
		FROM pg_class cl
		JOIN generate_subscripts(geo_columns, 1) s ON cl.relname = geo_columns[s][1]
		WHERE cl.relnamespace = current_schema()::regnamespace
		UNION ALL
		SELECT r.ev_class, deps.depth + 1
		FROM deps
		JOIN pg_depend d ON d.refobjid = deps.oid AND d.classid = 'pg_rewrite'::regclass
		JOIN pg_rewrite r ON r.oid = d.objid
		WHERE r.ev_class <> deps.oid
	)
	SELECT array_agg(v.name ORDER BY v.depth), array_agg(v.def ORDER BY v.depth)
	INTO view_names, view_defs
	FROM (
		SELECT cl.oid::regclass::text AS name, pg_get_viewdef(cl.oid) AS def, max(deps.depth) AS depth
		FROM deps
		JOIN pg_class cl ON cl.oid = deps.oid
		WHERE cl.relkind = 'v'
		GROUP BY cl.oid
	) v;

	FOR i IN REVERSE COALESCE(array_length(view_names, 1), 0)..1 LOOP
		EXECUTE 'DROP VIEW ' || view_names[i];
	END LOOP;

	FOR i IN 1..array_length(geo_columns, 1) LOOP
		EXECUTE format(
			'ALTER TABLE %I ALTER COLUMN %I DROP DEFAULT, ALTER COLUMN %I TYPE jsonb USING %I::jsonb, ALTER COLUMN %I SET DEFAULT %L::jsonb',
			geo_columns[i][1], geo_columns[i][2], geo_columns[i][2], geo_columns[i][2], geo_columns[i][2], '{"lon":0,"lat":0}'
		);
	END LOOP;

	FOR i IN 1..COALESCE(array_length(view_names, 1), 0) LOOP
		EXECUTE 'CREATE VIEW ' || view_names[i] || ' AS ' || view_defs[i];
	END LOOP;
END
$$`
