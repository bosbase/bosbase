package apis

import (
	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/tools/hook"
)

const adminOnlyRegistrationMessage = "Registration is closed. Only superusers can create users."

// registerAdminOnlyRegistration closes every self-service sign-up path when
// PB_ADMIN_ONLY_REGISTRATION is true: the record create endpoint (also used by
// batch and GraphQL) of auth collections, and OAuth2 sign-in that would create a
// new account. Superusers keep creating users through the records API, the
// dashboard and POST /api/admin/users. The variable is read on each request.
func registerAdminOnlyRegistration(app core.App) {
	app.OnRecordCreateRequest().Bind(&hook.Handler[*core.RecordRequestEvent]{
		Id:       "pbAdminOnlyRegistration",
		Priority: -1000,
		Func: func(e *core.RecordRequestEvent) error {
			if core.AdminOnlyRegistration() && e.Collection != nil && e.Collection.IsAuth() &&
				e.Collection.Name != core.CollectionNameSuperusers && !e.HasSuperuserAuth() {
				return e.ForbiddenError(adminOnlyRegistrationMessage, nil)
			}
			return e.Next()
		},
	})
	app.OnRecordAuthWithOAuth2Request().Bind(&hook.Handler[*core.RecordAuthWithOAuth2RequestEvent]{
		Id:       "pbAdminOnlyRegistration",
		Priority: -1000,
		Func: func(e *core.RecordAuthWithOAuth2RequestEvent) error {
			if core.AdminOnlyRegistration() && e.IsNewRecord && !e.HasSuperuserAuth() {
				return e.ForbiddenError(adminOnlyRegistrationMessage, nil)
			}
			return e.Next()
		},
	})
}
