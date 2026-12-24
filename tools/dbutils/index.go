package dbutils

import (
	"regexp"
	"strings"

	"github.com/bosbase/bosbase-enterprise/tools/tokenizer"
)

var (
	indexRegex       = regexp.MustCompile(`(?im)create\s+(unique\s+)?\s*index\s*(if\s+not\s+exists\s+)?(\S*)\s+on\s+(\S*)\s*\(([\s\S]*)\)(?:\s*where\s+([\s\S]*))?`)
	indexColumnRegex = regexp.MustCompile(`(?im)^([\s\S]+?)(?:\s+collate\s+([\w]+))?(?:\s+(asc|desc))?$`)
)

// IndexColumn represents a single parsed SQL index column.
type IndexColumn struct {
	Name    string `json:"name"` // identifier or expression
	Collate string `json:"collate"`
	Sort    string `json:"sort"`
}

// backtickIdentifierRegex matches string literals and quoted identifiers, so that
// backticks inside of literals are left untouched.
var backtickIdentifierRegex = regexp.MustCompile("'(?:[^']|'')*'|\"(?:[^\"]|\"\")*\"|`[^`]*`")

// Index represents a single parsed SQL CREATE INDEX expression.
type Index struct {
	SchemaName string        `json:"schemaName"`
	IndexName  string        `json:"indexName"`
	TableName  string        `json:"tableName"`
	Where      string        `json:"where"`
	Columns    []IndexColumn `json:"columns"`
	Unique     bool          `json:"unique"`
	Optional   bool          `json:"optional"`
}

// IsValid checks if the current Index contains the minimum required fields to be considered valid.
func (idx Index) IsValid() bool {
	return idx.IndexName != "" && idx.TableName != "" && len(idx.Columns) > 0
}

// Build returns a "CREATE INDEX" SQL string from the current index parts.
//
// Returns empty string if idx.IsValid() is false.
// This project uses PostgreSQL exclusively.
// The result is the definition to store in the collection: it keeps
// "COLLATE NOCASE", which BuildForDriver translates for PostgreSQL.
func (idx Index) Build() string {
	return idx.build("pgx", false)
}

// BuildForDriver returns the "CREATE INDEX" statement to execute with the driver.
func (idx Index) BuildForDriver(driver string) string {
	return idx.build(driver, true)
}

func (idx Index) build(driver string, execute bool) string {
	if !idx.IsValid() {
		return ""
	}

	quoteIdentifier := func(name string) string {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			return trimmed
		}
		if strings.HasPrefix(trimmed, "{{") || strings.HasPrefix(trimmed, "[[") {
			return trimmed
		}
		if strings.Contains(trimmed, "(") || strings.Contains(trimmed, " ") {
			return trimmed
		}
		switch {
		case strings.EqualFold(driver, "postgres"), strings.EqualFold(driver, "pgx"):
			return `"` + strings.ReplaceAll(trimmed, `"`, `""`) + `"`
		default:
			return "`" + strings.ReplaceAll(trimmed, "`", "``") + "`"
		}
	}

	isPostgres := strings.EqualFold(driver, "postgres") || strings.EqualFold(driver, "pgx")

	var str strings.Builder

	str.WriteString("CREATE ")

	if idx.Unique {
		str.WriteString("UNIQUE ")
	}

	str.WriteString("INDEX ")

	if idx.Optional {
		str.WriteString("IF NOT EXISTS ")
	}

	if idx.SchemaName != "" {
		str.WriteString(quoteIdentifier(idx.SchemaName))
		str.WriteString(".")
	}

	str.WriteString(quoteIdentifier(idx.IndexName))
	str.WriteString(" ")

	str.WriteString("ON ")
	str.WriteString(quoteIdentifier(idx.TableName))
	str.WriteString(" (")

	if len(idx.Columns) > 1 {
		str.WriteString("\n  ")
	}

	var hasCol bool
	for _, col := range idx.Columns {
		trimmedColName := strings.TrimSpace(col.Name)
		if trimmedColName == "" {
			continue
		}

		if hasCol {
			str.WriteString(",\n  ")
		}

		// PostgreSQL has no NOCASE collation: index the lower cased value instead,
		// which is also how the case insensitive lookups compare it
		nocase := isPostgres && strings.EqualFold(col.Collate, "nocase")
		if nocase && !execute {
			nocase = false
		}

		expr := trimmedColName
		if !strings.Contains(expr, "(") && !strings.Contains(expr, " ") && !strings.HasPrefix(expr, "[[") {
			expr = quoteIdentifier(expr)
		}
		if nocase {
			expr = "LOWER((" + expr + ")::text)"
		}
		str.WriteString(expr)

		if col.Collate != "" {
			if !nocase {
				str.WriteString(" COLLATE ")
				if isPostgres && !strings.EqualFold(col.Collate, "nocase") {
					str.WriteString(quoteIdentifier(col.Collate))
				} else {
					str.WriteString(col.Collate)
				}
			}
		}

		if col.Sort != "" {
			str.WriteString(" ")
			str.WriteString(strings.ToUpper(col.Sort))
		}

		hasCol = true
	}

	if hasCol && len(idx.Columns) > 1 {
		str.WriteString("\n")
	}

	str.WriteString(")")

	if idx.Where != "" {
		str.WriteString(" WHERE ")
		if isPostgres {
			str.WriteString(backtickIdentifierRegex.ReplaceAllStringFunc(idx.Where, func(m string) string {
				if m[0] != '`' {
					return m // string literal or already double quoted identifier
				}
				return `"` + strings.ReplaceAll(m[1:len(m)-1], `"`, `""`) + `"`
			}))
		} else {
			str.WriteString(idx.Where)
		}
	}

	return str.String()
}

// ParseIndex parses the provided "CREATE INDEX" SQL string into Index struct.
func ParseIndex(createIndexExpr string) Index {
	result := Index{}

	matches := indexRegex.FindStringSubmatch(createIndexExpr)
	if len(matches) != 7 {
		return result
	}

	trimChars := "`\"'[]\r\n\t\f\v "

	// Unique
	// ---
	result.Unique = strings.TrimSpace(matches[1]) != ""

	// Optional (aka. "IF NOT EXISTS")
	// ---
	result.Optional = strings.TrimSpace(matches[2]) != ""

	// SchemaName and IndexName
	// ---
	nameTk := tokenizer.NewFromString(matches[3])
	nameTk.Separators('.')

	nameParts, _ := nameTk.ScanAll()
	if len(nameParts) == 2 {
		result.SchemaName = strings.Trim(nameParts[0], trimChars)
		result.IndexName = strings.Trim(nameParts[1], trimChars)
	} else {
		result.IndexName = strings.Trim(nameParts[0], trimChars)
	}

	// TableName
	// ---
	result.TableName = strings.Trim(matches[4], trimChars)

	// Columns
	// ---
	columnsTk := tokenizer.NewFromString(matches[5])
	columnsTk.Separators(',')

	rawColumns, _ := columnsTk.ScanAll()

	result.Columns = make([]IndexColumn, 0, len(rawColumns))

	for _, col := range rawColumns {
		colMatches := indexColumnRegex.FindStringSubmatch(col)
		if len(colMatches) != 4 {
			continue
		}

		trimmedName := strings.Trim(colMatches[1], trimChars)
		if trimmedName == "" {
			continue
		}

		result.Columns = append(result.Columns, IndexColumn{
			Name:    trimmedName,
			Collate: strings.TrimSpace(colMatches[2]),
			Sort:    strings.ToUpper(colMatches[3]),
		})
	}

	// WHERE expression
	// ---
	result.Where = strings.TrimSpace(matches[6])

	return result
}

// FindSingleColumnUniqueIndex returns the first matching single column unique index.
func FindSingleColumnUniqueIndex(indexes []string, column string) (Index, bool) {
	var index Index

	for _, idx := range indexes {
		index := ParseIndex(idx)
		if index.Unique && len(index.Columns) == 1 && strings.EqualFold(normalizeIndexColumnName(index.Columns[0].Name), column) {
			return index, true
		}
	}

	return index, false
}

// Deprecated: Use `_, ok := FindSingleColumnUniqueIndex(indexes, column)` instead.
//
// HasColumnUniqueIndex loosely checks whether the specified column has
// a single column unique index (WHERE statements are ignored).
func HasSingleColumnUniqueIndex(column string, indexes []string) bool {
	_, ok := FindSingleColumnUniqueIndex(indexes, column)
	return ok
}

func normalizeIndexColumnName(name string) string {
	trimmed := strings.TrimSpace(name)
	trimmed = strings.Trim(trimmed, "`\"[]")
	if strings.HasPrefix(strings.ToUpper(trimmed), "LOWER(") && strings.HasSuffix(trimmed, ")") {
		inner := strings.TrimSpace(trimmed[len("LOWER(") : len(trimmed)-1])
		return normalizeIndexColumnName(inner)
	}
	return strings.Trim(trimmed, "`\"[]")
}
