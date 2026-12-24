package migrations

import (
	"fmt"
	"strings"

	"github.com/bosbase/bosbase-enterprise/core"
)

// Vector collections used an ivfflat index that was built on the empty table. An ivfflat index trains its lists from
// the rows that exist when it is built, so on a collection filled later a search could return fewer rows than the
// limit (or a single one). HNSW needs no training and works on empty and growing tables: the existing ivfflat indexes
// of the vector collections are replaced by an HNSW index on the same column and operator class.
func init() {
	core.SystemMigrations.Add(&core.Migration{
		Up: func(txApp core.App) error {
			var rows []struct {
				Name  string `db:"indexname"`
				Table string `db:"tablename"`
				Def   string `db:"indexdef"`
			}
			var n int
			if err := txApp.DB().NewQuery("SELECT count(*) FROM {{_vector_collections}}").Row(&n); err != nil || n == 0 {
				return err
			}
			err := txApp.DB().NewQuery(`
				SELECT i.indexname, i.tablename, i.indexdef
				FROM pg_indexes i
				JOIN {{_vector_collections}} c ON c.[[name]] = i.tablename
				WHERE i.schemaname = current_schema() AND i.indexdef ILIKE '%USING ivfflat%'
			`).All(&rows)
			if err != nil {
				return fmt.Errorf("listing the ivfflat indexes: %w", err)
			}
			for _, r := range rows {
				// pg_indexes omits the default operator class of ivfflat, but hnsw has no default: use the metric
				// that the index name carries (idx_<collection>_vector_<cosine|l2|ip|l1>)
				var opClass string
				switch {
				case strings.HasSuffix(r.Name, "_vector_cosine"):
					opClass = "vector_cosine_ops"
				case strings.HasSuffix(r.Name, "_vector_l2"):
					opClass = "vector_l2_ops"
				case strings.HasSuffix(r.Name, "_vector_ip"):
					opClass = "vector_ip_ops"
				case strings.HasSuffix(r.Name, "_vector_l1"):
					opClass = "vector_l1_ops"
				default:
					continue
				}
				def := fmt.Sprintf(`CREATE INDEX "%s" ON "%s" USING hnsw ("vector" %s)`, r.Name, r.Table, opClass)
				if _, err := txApp.DB().NewQuery(fmt.Sprintf(`DROP INDEX IF EXISTS "%s";`, r.Name)).Execute(); err != nil {
					return fmt.Errorf("dropping index %s: %w", r.Name, err)
				}
				if _, err := txApp.DB().NewQuery(def).Execute(); err != nil {
					return fmt.Errorf("creating the hnsw index %s: %w", r.Name, err)
				}
			}
			return nil
		},
		Down: func(txApp core.App) error { return nil },
	})
}
