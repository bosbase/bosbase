package core

import (
	"os"
	"strconv"
	"strings"
)

// SuperuserOnly reports whether the server is reserved for superusers.
func SuperuserOnly() bool {
	enabled, _ := strconv.ParseBool(strings.TrimSpace(os.Getenv("PB_SUPERUSER_ONLY")))
	return enabled
}

// AdminOnlyRegistration reports whether only superusers can create regular users.
// The env var PB_ADMIN_ONLY_REGISTRATION turns it on; it is off by default.
func AdminOnlyRegistration() bool {
	enabled, _ := strconv.ParseBool(strings.TrimSpace(os.Getenv("PB_ADMIN_ONLY_REGISTRATION")))
	return enabled
}

// DashboardEnabled reports whether the admin dashboard (/_/) is served. The env var PB_DASHBOARD_ENABLED turns it off
// (default: on). Only superusers can sign in to the dashboard, whatever this setting is.
func DashboardEnabled() bool {
	v := strings.TrimSpace(os.Getenv("PB_DASHBOARD_ENABLED"))
	if v == "" {
		return true
	}
	enabled, err := strconv.ParseBool(v)
	return err != nil || enabled
}
