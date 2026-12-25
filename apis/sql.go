package apis

import (
	"context"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/tools/router"
)

func bindSQLApi(app core.App, rg *router.RouterGroup[*core.RequestEvent]) {
	sub := rg.Group("/sql").Bind(RequireSuperuserAuth())
	sub.POST("/execute", sqlExecute)
}

type sqlExecuteRequest struct {
	Query string `json:"query" form:"query"`
}

type sqlExecuteResponse struct {
	Columns      []string   `json:"columns,omitempty"`
	Rows         [][]string `json:"rows,omitempty"`
	RowsAffected *int       `json:"rowsAffected,omitempty"`
}

func sqlExecute(e *core.RequestEvent) error {
	payload := new(sqlExecuteRequest)
	if err := e.BindBody(payload); err != nil {
		return e.BadRequestError("Failed to load the submitted data due to invalid formatting.", err)
	}

	query := strings.TrimSpace(payload.Query)
	if query == "" {
		return e.BadRequestError("Query is required.", nil)
	}

	result, err := executeSQLStatement(e.Request.Context(), sqlBuilder(e.App, query), query)
	if err != nil {
		return e.BadRequestError("Failed to execute SQL statement.", err)
	}

	return e.JSON(http.StatusOK, result)
}

// sqlBuilder picks the connection pool like app.DB() does: plain reads run concurrently, everything else on the
// writing connections.
func sqlBuilder(app core.App, query string) dbx.Builder {
	upper := strings.ToUpper(query)
	if strings.HasPrefix(upper, "SELECT") || strings.HasPrefix(upper, "WITH") {
		return app.ConcurrentDB()
	}
	return app.NonconcurrentDB()
}

// rawQuery keeps the statement as written: dbx would rewrite "{{x}}", "[[x]]" and "{:x}" inside string literals.
func rawQuery(builder dbx.Builder, query string) *dbx.Query {
	if db, ok := builder.(*dbx.DB); ok {
		return db.NewRawQuery(query)
	}
	return builder.NewQuery(query)
}

func executeSQLStatement(ctx context.Context, builder dbx.Builder, query string) (*sqlExecuteResponse, error) {
	if shouldQueryReturnRows(query) {
		rows, err := rawQuery(builder, query).WithContext(ctx).Rows()
		if err != nil {
			return nil, err
		}
		defer rows.Close()

		columns, err := rows.Columns()
		if err != nil {
			return nil, err
		}

		resultRows := make([][]string, 0)
		for rows.Next() {
			values, err := scanSQLRowValues(rows, len(columns))
			if err != nil {
				return nil, err
			}
			resultRows = append(resultRows, values)
		}

		if err := rows.Err(); err != nil {
			return nil, err
		}

		if len(columns) == 0 {
			columns = nil
		}
		if len(resultRows) == 0 {
			resultRows = nil
		}

		return &sqlExecuteResponse{
			Columns: columns,
			Rows:    resultRows,
		}, nil
	}

	result, err := rawQuery(builder, query).WithContext(ctx).Execute()
	if err != nil {
		return nil, err
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	affectedInt := int(affected)

	return &sqlExecuteResponse{
		Columns:      []string{"rows_affected"},
		Rows:         [][]string{{strconv.FormatInt(affected, 10)}},
		RowsAffected: &affectedInt,
	}, nil
}

// sqlNoise matches the comments, string literals and quoted identifiers of a statement.
var sqlNoise = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/|'(?:[^']|'')*'|"(?:[^"]|"")*"|\$\$.*?\$\$`)

var sqlReturning = regexp.MustCompile(`(?i)\bRETURNING\b`)

func shouldQueryReturnRows(raw string) bool {
	code := sqlNoise.ReplaceAllString(raw, " ")

	if sqlReturning.MatchString(code) {
		return true
	}

	fields := strings.Fields(strings.TrimLeft(code, "( \t\r\n"))
	if len(fields) == 0 {
		return false
	}

	switch strings.ToUpper(strings.TrimRight(fields[0], ";")) {
	case "SELECT", "WITH", "SHOW", "PRAGMA", "EXPLAIN", "TABLE", "VALUES", "DESCRIBE":
		return true
	default:
		return false
	}
}
