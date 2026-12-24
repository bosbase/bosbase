package dbutils

import (
	"fmt"
	"strings"
)

// normalizedJSONArray returns the column value as a jsonb array.
//
// The column could be a jsonb one or a plain one with a single value
// (eg. a single relation TEXT column), and because of the latter the value is
// converted with to_jsonb() since a plain text can't be cast to jsonb.
func normalizedJSONArray(column string) string {
	return fmt.Sprintf(
		`CASE WHEN [[%[1]s]] IS NULL OR [[%[1]s]]::text IN ('', 'null') THEN '[]'::jsonb WHEN jsonb_typeof(to_jsonb([[%[1]s]])) = 'array' THEN to_jsonb([[%[1]s]]) ELSE jsonb_build_array([[%[1]s]]) END`,
		column)
}

// JSONEach returns PostgreSQL jsonb_array_elements_text expression with
// some normalizations for non-json columns.
func JSONEach(column string) string {
	return "(SELECT jsonb_array_elements_text(" + normalizedJSONArray(column) + ") AS value)"
}

// JSONArrayLength returns a PostgreSQL jsonb_array_length expression with
// fallbacks for NULL or scalar values.
func JSONArrayLength(column string) string {
	return "jsonb_array_length(" + normalizedJSONArray(column) + ")"
}

// JSONExtract returns a PostgreSQL jsonb_path_query_first expression.
func JSONExtract(column string, path string) string {
	jsonPath := "$"
	if path != "" {
		if strings.HasPrefix(path, "[") {
			jsonPath += path
		} else {
			jsonPath += "." + path
		}
	}

	return fmt.Sprintf(
		"jsonb_path_query_first(COALESCE([[%s]]::jsonb, 'null'::jsonb), '%s')",
		column,
		strings.ReplaceAll(jsonPath, "'", "''"),
	)
}
