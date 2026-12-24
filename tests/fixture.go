package tests

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
)

// loadFixture replaces the collections and records of a freshly migrated app
// with the ones of the fixture.json file of the data directory (if there is one).
func loadFixture(app core.App) error {
	raw, err := os.ReadFile(filepath.Join(app.DataDir(), "fixture.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	data := map[string][]map[string]any{}
	if err := json.Unmarshal(raw, &data); err != nil {
		return err
	}

	existing := []*core.Collection{}
	if err := app.CollectionQuery().All(&existing); err != nil {
		return err
	}
	for _, c := range existing {
		kind := "TABLE"
		if c.IsView() {
			kind = "VIEW"
		}
		if _, err := app.DB().NewQuery(fmt.Sprintf(`DROP %s IF EXISTS "%s" CASCADE`, kind, c.Name)).Execute(); err != nil {
			return err
		}
	}
	if _, err := app.DB().NewQuery(`DELETE FROM "_collections"`).Execute(); err != nil {
		return err
	}

	insert := func(table string, rows []map[string]any) error {
		jsonCols := []string{}
		if err := app.DB().NewQuery("SELECT column_name FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = {:t} AND data_type IN ('json', 'jsonb')").
			Bind(dbx.Params{"t": table}).Column(&jsonCols); err != nil {
			return err
		}
		for _, row := range rows {
			for _, col := range jsonCols {
				if v, ok := row[col].(string); ok && json.Valid([]byte(v)) {
					row[col] = json.RawMessage(v)
				}
			}
			b, _ := json.Marshal(row)
			q := fmt.Sprintf(`INSERT INTO "%s" SELECT * FROM jsonb_populate_record(null::"%s", {:row}::jsonb)`, table, table)
			if _, err := app.DB().NewQuery(q).Bind(dbx.Params{"row": string(b)}).Execute(); err != nil {
				return fmt.Errorf("fixture %s %v: %w", table, row["id"], err)
			}
		}
		return nil
	}

	if err := insert("_collections", data["_collections"]); err != nil {
		return err
	}
	loaded := []*core.Collection{}
	if err := app.CollectionQuery().OrderBy("created").All(&loaded); err != nil {
		return err
	}
	views := []*core.Collection{}
	for _, c := range loaded {
		if c.IsView() {
			views = append(views, c)
			continue
		}
		if err := app.SyncRecordTableSchema(c, nil); err != nil {
			return fmt.Errorf("fixture table %s: %w", c.Name, err)
		}
		if err := insert(c.Name, data[c.Name]); err != nil {
			return err
		}
	}
	for i := 0; i < len(views); i++ { // views may depend on each other
		options := struct{ ViewQuery string }{}
		for _, row := range data["_collections"] {
			if row["name"] == views[i].Name {
				switch o := row["options"].(type) {
				case string:
					_ = json.Unmarshal([]byte(o), &options)
				case json.RawMessage:
					_ = json.Unmarshal(o, &options)
				}
			}
		}
		if err := app.SaveView(views[i].Name, options.ViewQuery); err != nil {
			return fmt.Errorf("fixture view %s: %w", views[i].Name, err)
		}
	}

	if err := app.ReloadCachedCollections(); err != nil {
		return err
	}

	// the view fields of the fixture could be outdated, and then every
	// collection change would update the views too
	for _, c := range views {
		view, err := app.FindCollectionByNameOrId(c.Id)
		if err != nil {
			return err
		}
		view.Fields, err = app.CreateViewFields(view.ViewQuery)
		if err != nil {
			return fmt.Errorf("fixture view fields %s: %w", view.Name, err)
		}
		if err := app.SaveNoValidate(view); err != nil {
			return fmt.Errorf("fixture view %s: %w", view.Name, err)
		}
	}

	return loadFixtureSettings(app, data["_params"])
}

// loadFixtureSettings applies and persists the settings of the fixture.
func loadFixtureSettings(app core.App, rows []map[string]any) error {
	for _, row := range rows {
		if row["id"] != "settings" {
			continue
		}
		raw, err := json.Marshal(row["value"])
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, app.Settings()); err != nil {
			return err
		}
		return app.Save(app.Settings())
	}
	return nil
}
