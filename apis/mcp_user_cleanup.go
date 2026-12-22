package apis

import (
	"github.com/bosbase/bosbase-enterprise/core"

	"dbx"
)

// mcpBindUserCleanup removes the private AI data of a deleted auth record: memories (with
// their versions and links), conversations, activity, space memberships and LLM channels
// (they hold API keys). The memories of the shared spaces belong to the space and stay.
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

	targets := []struct{ table, column string }{
		{mcpEdgesTable, "owner"},
		{mcpMemoriesTable, "owner"},
		{mcpConversationsTable, "owner"},
		{mcpActivityTable, "owner"},
		{mcpSpaceMembersTable, "member"},
		{"_llm_channels", "owner"},
	}
	for _, t := range targets {
		if _, err := app.DB().Delete(t.table, dbx.HashExp{t.column: id}).Execute(); err != nil {
			app.Logger().Warn("Failed to delete the AI data of a removed user", "table", t.table, "user", id, "error", err)
		}
	}
}
