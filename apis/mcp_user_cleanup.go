package apis

import (
	"database/sql"
	"errors"

	"github.com/bosbase/bosbase-enterprise/core"

	"dbx"
)

// mcpBindUserCleanup removes the private AI data of a deleted auth record: memories (with
// their versions and links), conversations, activity, space memberships, LLM channels and
// storage providers (they hold API keys). The memories of the shared spaces belong to the
// space and stay, and a space owned by the user is handed over to another member.
func mcpBindUserCleanup(app core.App) {
	app.OnRecordAfterDeleteSuccess().BindFunc(func(e *core.RecordEvent) error {
		if c := e.Record.Collection(); c != nil && c.IsAuth() {
			mcpDeleteUserData(e.App, e.Record.Id)
		}
		return e.Next()
	})
}

func mcpDeleteUserData(app core.App, id string) {
	// the data is keyed by the record id only, keep it if another auth record has the same one
	if _, err := mcpFindAuthRecord(app, id); err == nil {
		return
	}

	mcpHandOverSpaces(app, id)

	targets := []struct{ table, column string }{
		{mcpEdgesTable, "owner"},
		{mcpMemoriesTable, "owner"},
		{mcpConversationsTable, "owner"},
		{mcpActivityTable, "owner"},
		{mcpSpaceMembersTable, "member"},
		{"_llm_channels", "owner"},
		{storageProvidersTable, "owner"},
	}
	for _, t := range targets {
		if _, err := app.DB().Delete(t.table, dbx.HashExp{t.column: id}).Execute(); err != nil {
			app.Logger().Warn("Failed to delete the AI data of a removed user", "table", t.table, "user", id, "error", err)
		}
	}
}

// mcpHandOverSpaces gives every space owned by a removed user to the longest standing admin, or member.
func mcpHandOverSpaces(app core.App, owner string) {
	var spaces []string
	err := app.DB().NewQuery("SELECT [[id]] FROM {{" + mcpSpacesTable + "}} WHERE [[owner]] = {:owner}").
		Bind(dbx.Params{"owner": owner}).Column(&spaces)
	if err != nil {
		app.Logger().Warn("Failed to list the spaces of a removed user", "user", owner, "error", err)
		return
	}
	for _, space := range spaces {
		var next struct {
			Id         string `db:"id"`
			Member     string `db:"member"`
			Collection string `db:"memberCollection"`
		}
		err := app.DB().NewQuery("SELECT [[id]], [[member]], [[memberCollection]] FROM {{" + mcpSpaceMembersTable + "}} " +
			"WHERE [[space]] = {:space} AND [[member]] <> {:owner} AND [[status]] = 'active' " +
			"ORDER BY ([[role]] = 'admin') DESC, [[created]], [[id]] LIMIT 1").
			Bind(dbx.Params{"space": space, "owner": owner}).One(&next)
		if errors.Is(err, sql.ErrNoRows) {
			continue // nobody is left in the space
		}
		if err == nil {
			err = app.RunInTransaction(func(tx core.App) error {
				if _, err := tx.DB().NewQuery("UPDATE {{" + mcpSpacesTable + "}} SET [[owner]] = {:owner}, [[ownerCollection]] = {:collection}, [[updated]] = NOW() WHERE [[id]] = {:space}").
					Bind(dbx.Params{"owner": next.Member, "collection": next.Collection, "space": space}).Execute(); err != nil {
					return err
				}
				_, err := tx.DB().NewQuery("UPDATE {{" + mcpSpaceMembersTable + "}} SET [[role]] = 'owner', [[updated]] = NOW() WHERE [[id]] = {:id}").
					Bind(dbx.Params{"id": next.Id}).Execute()
				return err
			})
		}
		if err != nil {
			app.Logger().Warn("Failed to hand over the space of a removed user", "space", space, "user", owner, "error", err)
		}
	}
}
