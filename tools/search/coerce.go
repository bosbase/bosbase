package search

// PostgreSQL is strictly typed and rejects comparisons between different types
// (eg. "boolean = integer" or LIKE on a jsonb column), while the filter
// language lets any operand be compared with any other one.
//
// The helpers below adapt the operands of an expression to the type of the
// column that takes part in it. Operands whose types already match are left
// untouched, so that the usual comparisons can still use the column indexes.

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/tools/security"
	"github.com/ganigeorgiev/fexpr"
	"github.com/spf13/cast"
)

// ValueKind describes the database type of a resolved operand.
type ValueKind int

const (
	// KindUnknown is used for values and for columns without type information.
	KindUnknown ValueKind = iota
	KindText
	KindBool
	KindNumber
	KindTimestamp
	KindList   // jsonb array of a multiple values field
	KindJSON   // jsonb value extracted from a json field
	KindOpaque // whole geo point object
)

// timestampFormat is the to_char() equivalent of types.DefaultDateLayout.
const timestampFormat = `YYYY-MM-DD HH24:MI:SS.MS"Z"`

// asText returns the textual form of a typed column operand.
func asText(r *ResolverResult) *ResolverResult {
	clone := *r

	switch r.Kind {
	case KindUnknown, KindText:
		return r
	case KindTimestamp:
		clone.Identifier = fmt.Sprintf(
			"COALESCE(to_char(NULLIF(%s::text, '')::timestamptz AT TIME ZONE 'UTC', '%s'), '')",
			r.Identifier,
			timestampFormat,
		)
	case KindJSON:
		// unquotes the json strings
		clone.Identifier = "(" + r.Identifier + " #>> '{}')"
	default:
		clone.Identifier = "(" + r.Identifier + ")::text"
	}

	clone.Kind = KindText
	clone.NoCoalesce = false

	return &clone
}

// scalarValue returns the Go value of a non-column operand
// (a bound literal or one of the TRUE, FALSE and integer tokens).
func scalarValue(r *ResolverResult) (any, bool) {
	if r.Kind != KindUnknown {
		return nil, false
	}

	if len(r.Params) == 0 {
		switch r.Identifier {
		case "TRUE":
			return true, true
		case "FALSE":
			return false, true
		}
		if n, err := strconv.Atoi(r.Identifier); err == nil {
			return n, true
		}
		return nil, false
	}

	return literalParamValue(r)
}

func isEmptyOperand(r *ResolverResult) bool {
	return r.Kind == KindUnknown && (isEmptyIdentifier(r) || (len(r.Params) == 1 && hasEmptyParamValue(r)))
}

func paramOperand(value any) *ResolverResult {
	name := "tc" + security.PseudorandomString(8)

	return &ResolverResult{
		Identifier: "{:" + name + "}",
		Params:     dbx.Params{name: value},
	}
}

var timestampLayouts = []string{
	"2006-01-02",
	"2006-01-02 15:04",
	"2006-01-02 15:04:05",
	"2006-01-02 15:04:05Z07:00",
	"2006-01-02T15:04:05",
	time.RFC3339,
}

func isTimestamp(value string) bool {
	for _, layout := range timestampLayouts {
		if _, err := time.Parse(layout, value); err == nil {
			return true
		}
	}
	return false
}

// valueAs converts a scalar value to an operand of the specified column kind.
// It returns false when the value can't represent a value of that kind.
func valueAs(kind ValueKind, value any, original *ResolverResult) (*ResolverResult, bool) {
	switch kind {
	case KindBool:
		if _, ok := value.(bool); ok {
			return original, true
		}
		switch strings.ToLower(cast.ToString(value)) {
		case "true", "1":
			return &ResolverResult{Identifier: "TRUE"}, true
		case "false", "0":
			return &ResolverResult{Identifier: "FALSE"}, true
		}
	case KindNumber:
		if isNumberValue(value) && len(original.Params) > 0 {
			return original, true
		}
		if b, ok := value.(bool); ok {
			value = 0
			if b {
				value = 1
			}
		}
		if n, err := strconv.ParseFloat(cast.ToString(value), 64); err == nil {
			return paramOperand(n), true
		}
	case KindTimestamp:
		if s, ok := value.(string); ok && isTimestamp(s) {
			return original, true
		}
	case KindText:
		if _, ok := value.(string); ok {
			return original, true
		}
		return paramOperand(cast.ToString(value)), true
	}

	return nil, false
}

// orderedJSONOperands converts the values that are not valid JSON before
// ordering them against a json value (eg. data.name > "abc").
func orderedJSONOperands(left, right *ResolverResult) (*ResolverResult, *ResolverResult) {
	toJSON := func(column, value *ResolverResult) *ResolverResult {
		if column.Kind != KindJSON || value.Kind == KindJSON {
			return value
		}
		if len(value.Params) == 1 {
			for _, v := range value.Params {
				if str, ok := v.(string); !ok || json.Valid([]byte(str)) {
					return value
				}
			}
		} else if value.Identifier != "TRUE" && value.Identifier != "FALSE" {
			return value
		}
		return &ResolverResult{Identifier: castToJSONB(value), Params: value.Params}
	}

	return toJSON(right, left), toJSON(left, right)
}

// coerceOperands adapts the operands of an equality or ordering expression.
func coerceOperands(left, right *ResolverResult) (*ResolverResult, *ResolverResult) {
	lColumn, rColumn := left.Kind != KindUnknown, right.Kind != KindUnknown

	switch {
	case lColumn && rColumn:
		if left.Kind == right.Kind {
			if left.Kind == KindOpaque {
				return asText(left), asText(right)
			}
			return left, right
		}
		if left.Kind == KindJSON {
			return left, asJSON(right)
		}
		if right.Kind == KindJSON {
			return asJSON(left), right
		}
		return asText(left), asText(right)
	case lColumn:
		return coerceColumnValue(left, right)
	case rColumn:
		r, l := coerceColumnValue(right, left)
		return l, r
	default:
		return coerceValues(left, right)
	}
}

func asJSON(r *ResolverResult) *ResolverResult {
	clone := *r
	if r.Kind == KindTimestamp {
		clone = *asText(r)
	}
	clone.Identifier = "to_jsonb(" + clone.Identifier + ")"
	clone.Kind = KindJSON
	clone.NoCoalesce = true
	return &clone
}

func coerceColumnValue(column, value *ResolverResult) (*ResolverResult, *ResolverResult) {
	// json fields have their own casting rules (see castToJSONB)
	if column.Kind == KindJSON {
		return column, value
	}

	// an expression that compares with NULL is valid for every type
	if strings.EqualFold(value.Identifier, "null") {
		if column.Kind == KindText {
			return column, value
		}
		return asText(column), value
	}

	if isEmptyOperand(value) {
		return asText(column), value
	}

	v, ok := scalarValue(value)
	if !ok {
		return column, value // some other expression (function call, etc.)
	}

	if converted, ok := valueAs(column.Kind, v, value); ok {
		return column, converted
	}

	return asText(column), paramOperand(cast.ToString(v))
}

// coerceValues handles the comparisons with a TRUE or FALSE token that don't involve a column.
func coerceValues(left, right *ResolverResult) (*ResolverResult, *ResolverResult) {
	isBoolToken := func(r *ResolverResult) bool {
		return len(r.Params) == 0 && (r.Identifier == "TRUE" || r.Identifier == "FALSE")
	}

	toText := func(r *ResolverResult) *ResolverResult {
		if v, ok := scalarValue(r); ok {
			return paramOperand(cast.ToString(v))
		}
		return r
	}

	var other *ResolverResult
	// numbers can't be checked for emptiness
	isNumber := func(r *ResolverResult) bool {
		v, ok := literalParamValue(r)
		return ok && isNumberValue(v)
	}
	if isNumber(left) && isEmptyOperand(right) {
		return toText(left), right
	}
	if isNumber(right) && isEmptyOperand(left) {
		return left, toText(right)
	}

	switch {
	case isBoolToken(left):
		other = right
	case isBoolToken(right):
		other = left
	default:
		return left, right
	}

	if isEmptyOperand(other) {
		if other == right {
			return toText(left), right
		}
		return left, toText(right)
	}

	v, ok := scalarValue(other)
	if !ok {
		return left, right
	}

	converted, ok := valueAs(KindBool, v, other)
	if !ok {
		return toText(left), toText(right)
	}

	if other == right {
		return left, converted
	}
	return converted, right
}

// resolveJSONNullExpr builds the equality with NULL for a json value, matching
// both the missing values (SQL NULL) and the JSON null.
func resolveJSONNullExpr(left *ResolverResult, op fexpr.SignOp, right *ResolverResult) (dbx.Expression, bool) {
	column, other := left, right
	if column.Kind != KindJSON {
		column, other = right, left
	}
	if column.Kind != KindJSON || !strings.EqualFold(other.Identifier, "null") {
		return nil, false
	}

	sign := "="
	switch op {
	case fexpr.SignEq, fexpr.SignAnyEq:
	case fexpr.SignNeq, fexpr.SignAnyNeq:
		sign = "!="
	default:
		return nil, false
	}

	return dbx.NewExp(
		fmt.Sprintf("COALESCE(%s, 'null'::jsonb) %s 'null'::jsonb", column.Identifier, sign),
		column.Params,
	), true
}

// resolveListExpr builds the expressions that are specific to the multiple
// values fields. It returns false when the generic expression should be used.
func resolveListExpr(left *ResolverResult, op fexpr.SignOp, right *ResolverResult) (dbx.Expression, bool) {
	list, value, inverse := left, right, false
	if list.Kind != KindList {
		list, value, inverse = right, left, true
	}
	if list.Kind != KindList || value.Kind != KindUnknown {
		return nil, false
	}

	switch op {
	case fexpr.SignEq, fexpr.SignNeq, fexpr.SignAnyEq, fexpr.SignAnyNeq:
	default:
		return nil, false
	}

	equal := op == fexpr.SignEq || op == fexpr.SignAnyEq

	// empty list check
	if isEmptyOperand(value) || strings.EqualFold(value.Identifier, "null") {
		sign := "="
		if !equal {
			sign = "!="
		}
		return dbx.NewExp(
			fmt.Sprintf("jsonb_array_length(COALESCE(%s, '[]'::jsonb)) %s 0", list.Identifier, sign),
			list.Params,
		), true
	}

	if op != fexpr.SignAnyEq && op != fexpr.SignAnyNeq {
		return nil, false
	}

	v, ok := scalarValue(value)
	if !ok {
		return nil, false
	}
	element := paramOperand(cast.ToString(v))

	sign := "="
	if !equal {
		sign = "!="
	}
	alias := "__el" + security.PseudorandomString(6)

	column := fmt.Sprintf("jsonb_array_elements_text(COALESCE(%s, '[]'::jsonb)) AS {{%s}}([[value]])", list.Identifier, alias)

	operands := [2]string{"[[" + alias + ".value]]", element.Identifier}
	if inverse {
		operands[0], operands[1] = operands[1], operands[0]
	}

	return dbx.NewExp(
		fmt.Sprintf("EXISTS (SELECT 1 FROM %s WHERE %s %s %s)", column, operands[0], sign, operands[1]),
		mergeParams(list.Params, element.Params),
	), true
}
