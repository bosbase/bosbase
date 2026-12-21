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
