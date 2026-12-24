package core

import (
	"fmt"

	"dbx"
)

type dependentView struct {
	Name    string `db:"name"` // quoted and ready to be used in a statement
	RelName string `db:"relname"`
	Def     string `db:"def"`
}

// suspendDependentViews drops the views that directly or indirectly select from
// the table or view and returns a function that creates them again. If the
// relation is itself a view it is dropped too, but not created again.
//
// PostgreSQL doesn't allow dropping a column or a view that another view depends
// on, so this is needed to replace them. It must be called within a transaction.
func suspendDependentViews(txApp App, relation string) (func() error, error) {
	views := []dependentView{}

	// ordered so that a view comes after the views that it selects from
	err := txApp.DB().NewQuery(`
		WITH RECURSIVE deps AS (
			SELECT cl.oid, 0 AS depth
			FROM pg_class cl
			WHERE cl.relnamespace = current_schema()::regnamespace AND cl.relname = {:relation}
			UNION ALL
			SELECT r.ev_class, deps.depth + 1
			FROM deps
			JOIN pg_depend d ON d.refobjid = deps.oid AND d.classid = 'pg_rewrite'::regclass
			JOIN pg_rewrite r ON r.oid = d.objid
			WHERE r.ev_class <> deps.oid
		)
		SELECT v.name, v.relname, v.def
		FROM (
			SELECT cl.oid::regclass::text AS name, cl.relname::text AS relname, pg_get_viewdef(cl.oid) AS def, max(deps.depth) AS depth
			FROM deps
			JOIN pg_class cl ON cl.oid = deps.oid
			WHERE cl.relkind = 'v'
			GROUP BY cl.oid
		) v
		ORDER BY v.depth
	`).Bind(dbx.Params{"relation": relation}).All(&views)
	if err != nil {
		return nil, fmt.Errorf("failed to list the views of %s: %w", relation, err)
	}

	for i := len(views) - 1; i >= 0; i-- {
		if _, err := txApp.DB().NewQuery("DROP VIEW " + views[i].Name).Execute(); err != nil {
			return nil, fmt.Errorf("failed to drop the view %s: %w", views[i].Name, err)
		}
	}

	restore := func() error {
		for _, view := range views {
			if view.RelName == relation {
				continue
			}
			if _, err := txApp.DB().NewQuery("CREATE VIEW " + view.Name + " AS " + view.Def).Execute(); err != nil {
				return fmt.Errorf("the view %s doesn't work with the changes: %w", view.Name, err)
			}
		}
		return nil
	}

	return restore, nil
}
