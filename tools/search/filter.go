package search

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/tools/security"
	"github.com/bosbase/bosbase-enterprise/tools/store"
	"github.com/ganigeorgiev/fexpr"
	"github.com/spf13/cast"
)

// FilterData is a filter expression string following the `fexpr` package grammar.
//
// The filter string can also contain dbx placeholder parameters (eg. "title = {:name}"),
// that will be safely replaced and properly quoted inplace with the placeholderReplacements values.
//
// Example:
//
//	var filter FilterData = "id = null || (name = 'test' && status = true) || (total >= {:min} && total <= {:max})"
//	resolver := search.NewSimpleFieldResolver("id", "name", "status")
//	expr, err := filter.BuildExpr(resolver, dbx.Params{"min": 100, "max": 200})
type FilterData string

// parsedFilterData holds a cache with previously parsed filter data expressions
// (initialized with some preallocated empty data map)
var parsedFilterData = store.New(make(map[string][]fexpr.ExprGroup, 50))

// BuildExpr parses the current filter data and returns a new db WHERE expression.
//
// The filter string can also contain dbx placeholder parameters (eg. "title = {:name}"),
// that will be safely replaced and properly quoted inplace with the placeholderReplacements values.
//
// The parsed expressions are limited up to DefaultFilterExprLimit.
// Use [FilterData.BuildExprWithLimit] if you want to set a custom limit.
func (f FilterData) BuildExpr(
	fieldResolver FieldResolver,
	placeholderReplacements ...dbx.Params,
) (dbx.Expression, error) {
	return f.BuildExprWithLimit(fieldResolver, DefaultFilterExprLimit, placeholderReplacements...)
}

// BuildExpr parses the current filter data and returns a new db WHERE expression.
//
// The filter string can also contain dbx placeholder parameters (eg. "title = {:name}"),
// that will be safely replaced and properly quoted inplace with the placeholderReplacements values.
func (f FilterData) BuildExprWithLimit(
	fieldResolver FieldResolver,
	maxExpressions int,
	placeholderReplacements ...dbx.Params,
) (dbx.Expression, error) {
	raw := string(f)

	// replace the placeholder params in the raw string filter
	for _, p := range placeholderReplacements {
		for key, value := range p {
			var replacement string
			switch v := value.(type) {
			case nil:
				replacement = "null"
			case bool, float64, float32, int, int64, int32, int16, int8, uint, uint64, uint32, uint16, uint8:
				replacement = cast.ToString(v)
			default:
				replacement = cast.ToString(v)

				// try to json serialize as fallback
				if replacement == "" {
					raw, _ := json.Marshal(v)
					replacement = string(raw)
				}

				replacement = strconv.Quote(replacement)
			}
			raw = strings.ReplaceAll(raw, "{:"+key+"}", replacement)
		}
	}

	cacheKey := raw + "/" + strconv.Itoa(maxExpressions)

	if data, ok := parsedFilterData.GetOk(cacheKey); ok {
		return buildParsedFilterExpr(data, fieldResolver, &maxExpressions)
	}

	data, err := fexpr.Parse(raw)
	if err != nil {
		// depending on the users demand we may allow empty expressions
		// (aka. expressions consisting only of whitespaces or comments)
		// but for now disallow them as it seems unnecessary
		// if errors.Is(err, fexpr.ErrEmpty) {
		// return dbx.NewExp("1=1"), nil
		// }

		return nil, err
	}

	// store in cache
	// (the limit size is arbitrary and it is there to prevent the cache growing too big)
	parsedFilterData.SetIfLessThanLimit(cacheKey, data, 500)

	return buildParsedFilterExpr(data, fieldResolver, &maxExpressions)
}

func buildParsedFilterExpr(data []fexpr.ExprGroup, fieldResolver FieldResolver, maxExpressions *int) (dbx.Expression, error) {
	if len(data) == 0 {
		return nil, fexpr.ErrEmpty
	}

	result := &concatExpr{separator: " "}

	for _, group := range data {
		var expr dbx.Expression
		var exprErr error

		switch item := group.Item.(type) {
		case fexpr.Expr:
			if *maxExpressions <= 0 {
				return nil, ErrFilterExprLimit
			}

			*maxExpressions--

			expr, exprErr = resolveTokenizedExpr(item, fieldResolver)
		case fexpr.ExprGroup:
			expr, exprErr = buildParsedFilterExpr([]fexpr.ExprGroup{item}, fieldResolver, maxExpressions)
		case []fexpr.ExprGroup:
			expr, exprErr = buildParsedFilterExpr(item, fieldResolver, maxExpressions)
		default:
			exprErr = errors.New("unsupported expression item")
		}

		if exprErr != nil {
			return nil, exprErr
		}

		if len(result.parts) > 0 {
			var op string
			if group.Join == fexpr.JoinOr {
				op = "OR"
			} else {
				op = "AND"
			}
			result.parts = append(result.parts, &opExpr{op})
		}

		result.parts = append(result.parts, expr)
	}

	return result, nil
}

func resolveTokenizedExpr(expr fexpr.Expr, fieldResolver FieldResolver) (dbx.Expression, error) {
	lResult, lErr := resolveToken(expr.Left, fieldResolver)
	if lErr != nil || lResult.Identifier == "" {
		return nil, fmt.Errorf("invalid left operand %q - %v", expr.Left.Literal, lErr)
	}

	rResult, rErr := resolveToken(expr.Right, fieldResolver)
	if rErr != nil || rResult.Identifier == "" {
		return nil, fmt.Errorf("invalid right operand %q - %v", expr.Right.Literal, rErr)
	}

	return buildResolversExpr(lResult, expr.Op, rResult)
}

func buildResolversExpr(
	left *ResolverResult,
	op fexpr.SignOp,
	right *ResolverResult,
) (dbx.Expression, error) {
	var expr dbx.Expression

	left, right = normalizeLiteralOperands(left, right)

	// the operands adapted to the column types (the originals are used for the multi-match expressions)
	l, r := left, right
	switch op {
	case fexpr.SignLike, fexpr.SignAnyLike, fexpr.SignNlike, fexpr.SignAnyNlike:
		l, r = asText(left), asText(right)
		if l.Kind == KindUnknown && len(l.Params) == 0 && (l.Identifier == "TRUE" || l.Identifier == "FALSE") {
			l = &ResolverResult{Identifier: "'" + strings.ToLower(l.Identifier) + "'"}
		} else if len(r.Params) == 0 {
			if v, ok := literalParamValue(l); ok {
				l = paramOperand(cast.ToString(v))
			}
		}
	default:
		if list, ok := resolveListExpr(left, op, right); ok {
			expr = list
		} else if isNull, ok := resolveJSONNullExpr(left, op, right); ok {
			expr = isNull
		} else {
			l, r = coerceOperands(left, right)
			switch op {
			case fexpr.SignEq, fexpr.SignAnyEq, fexpr.SignNeq, fexpr.SignAnyNeq:
			default:
				l, r = orderedJSONOperands(l, r)
			}
		}
	}

	if expr == nil {
		switch op {
		case fexpr.SignEq, fexpr.SignAnyEq:
			expr = resolveEqualExpr(true, l, r)
		case fexpr.SignNeq, fexpr.SignAnyNeq:
			expr = resolveEqualExpr(false, l, r)
		case fexpr.SignLike, fexpr.SignAnyLike:
			// the right side is a column and therefor wrap it with "%" for contains like behavior
			if len(r.Params) == 0 {
				expr = dbx.NewExp(fmt.Sprintf("%s LIKE ('%%' || %s || '%%') ESCAPE '\\'", l.Identifier, r.Identifier), l.Params)
			} else {
				expr = dbx.NewExp(fmt.Sprintf("%s LIKE %s ESCAPE '\\'", l.Identifier, r.Identifier), mergeParams(l.Params, wrapLikeParams(r.Params)))
			}
		case fexpr.SignNlike, fexpr.SignAnyNlike:
			// the right side is a column and therefor wrap it with "%" for not-contains like behavior
			if len(r.Params) == 0 {
				expr = dbx.NewExp(fmt.Sprintf("%s NOT LIKE ('%%' || %s || '%%') ESCAPE '\\'", l.Identifier, r.Identifier), l.Params)
			} else {
				expr = dbx.NewExp(fmt.Sprintf("%s NOT LIKE %s ESCAPE '\\'", l.Identifier, r.Identifier), mergeParams(l.Params, wrapLikeParams(r.Params)))
			}
		case fexpr.SignLt, fexpr.SignAnyLt:
			expr = dbx.NewExp(fmt.Sprintf("%s < %s", l.Identifier, r.Identifier), mergeParams(l.Params, r.Params))
		case fexpr.SignLte, fexpr.SignAnyLte:
			expr = dbx.NewExp(fmt.Sprintf("%s <= %s", l.Identifier, r.Identifier), mergeParams(l.Params, r.Params))
		case fexpr.SignGt, fexpr.SignAnyGt:
			expr = dbx.NewExp(fmt.Sprintf("%s > %s", l.Identifier, r.Identifier), mergeParams(l.Params, r.Params))
		case fexpr.SignGte, fexpr.SignAnyGte:
			expr = dbx.NewExp(fmt.Sprintf("%s >= %s", l.Identifier, r.Identifier), mergeParams(l.Params, r.Params))
		}

	}

	if expr == nil {
		return nil, fmt.Errorf("unknown expression operator %q", op)
	}

	// multi-match expressions
	if !isAnyMatchOp(op) {
		if left.MultiMatchSubQuery != nil && right.MultiMatchSubQuery != nil {
			mm := &manyVsManyExpr{
				left:  left,
				right: right,
				op:    op,
			}

			expr = dbx.Enclose(dbx.And(expr, mm))
		} else if left.MultiMatchSubQuery != nil {
			mm := &manyVsOneExpr{
				noCoalesce:   left.NoCoalesce,
				kind:         left.Kind,
				subQuery:     left.MultiMatchSubQuery,
				op:           op,
				otherOperand: right,
			}

			expr = dbx.Enclose(dbx.And(expr, mm))
		} else if right.MultiMatchSubQuery != nil {
			mm := &manyVsOneExpr{
				noCoalesce:   right.NoCoalesce,
				kind:         right.Kind,
				subQuery:     right.MultiMatchSubQuery,
				op:           op,
				otherOperand: left,
				inverse:      true,
			}

			expr = dbx.Enclose(dbx.And(expr, mm))
		}
	}

	if left.AfterBuild != nil {
		expr = left.AfterBuild(expr)
	}

	if right.AfterBuild != nil {
		expr = right.AfterBuild(expr)
	}

	return expr, nil
}

// literalParamValue returns the value of a bare literal operand (eg. a number or text token
// resolved to a single "{:placeholder}").
func literalParamValue(r *ResolverResult) (any, bool) {
	if r == nil || len(r.Params) != 1 || r.MultiMatchSubQuery != nil || r.NoCoalesce {
		return nil, false
	}
	for name, v := range r.Params {
		if r.Identifier == "{:"+name+"}" {
			return v, true
		}
	}
	return nil, false
}

func isNumberValue(v any) bool {
	switch v.(type) {
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return true
	default:
		return false
	}
}

// normalizeLiteralOperands makes the comparisons between two literals (eg. "1=1", "1<2", "1='1'")
// valid in PostgreSQL, which otherwise infers both parameters as text and can't encode the numbers:
// two numbers are compared as numeric and a number vs a text as text.
func normalizeLiteralOperands(left, right *ResolverResult) (*ResolverResult, *ResolverResult) {
	lv, lok := literalParamValue(left)
	rv, rok := literalParamValue(right)
	if !lok || !rok {
		return left, right
	}

	lNum, rNum := isNumberValue(lv), isNumberValue(rv)
	switch {
	case lNum && rNum:
		return castLiteralOperand(left, "numeric"), castLiteralOperand(right, "numeric")
	case lNum:
		return literalOperandAsText(left), right
	case rNum:
		return left, literalOperandAsText(right)
	default:
		return left, right
	}
}

func castLiteralOperand(r *ResolverResult, sqlType string) *ResolverResult {
	clone := *r
	clone.Identifier = "(" + r.Identifier + "::" + sqlType + ")"
	return &clone
}

func literalOperandAsText(r *ResolverResult) *ResolverResult {
	clone := *r
	clone.Params = dbx.Params{}
	for name, v := range r.Params {
		clone.Params[name] = cast.ToString(v)
	}
	return &clone
}

var normalizedIdentifiers = map[string]string{
	// if `null` field is missing, treat `null` identifier as NULL token
	"null": "NULL",
	// if `true` field is missing, treat `true` identifier as TRUE token
	"true": "TRUE",
	// if `false` field is missing, treat `false` identifier as FALSE token
	"false": "FALSE",
}

func resolveToken(token fexpr.Token, fieldResolver FieldResolver) (*ResolverResult, error) {
	switch token.Type {
	case fexpr.TokenIdentifier:
		// check for macros
		// ---
		if macroFunc, ok := identifierMacros[token.Literal]; ok {
			placeholder := "t" + security.PseudorandomString(8)

			macroValue, err := macroFunc()
			if err != nil {
				return nil, err
			}

			return &ResolverResult{
				Identifier: "{:" + placeholder + "}",
				Params:     dbx.Params{placeholder: macroValue},
			}, nil
		}

		// custom resolver
		// ---
		result, err := fieldResolver.Resolve(token.Literal)
		if err != nil || result.Identifier == "" {
			for k, v := range normalizedIdentifiers {
				if strings.EqualFold(k, token.Literal) {
					return &ResolverResult{Identifier: v}, nil
				}
			}
			return nil, err
		}

		return result, err
	case fexpr.TokenText:
		placeholder := "t" + security.PseudorandomString(8)

		return &ResolverResult{
			Identifier: "{:" + placeholder + "}",
			Params:     dbx.Params{placeholder: token.Literal},
		}, nil
	case fexpr.TokenNumber:
		placeholder := "t" + security.PseudorandomString(8)

		return &ResolverResult{
			Identifier: "{:" + placeholder + "}",
			Params:     dbx.Params{placeholder: cast.ToFloat64(token.Literal)},
		}, nil
	case fexpr.TokenFunction:
		fn, ok := TokenFunctions[token.Literal]
		if !ok {
			return nil, fmt.Errorf("unknown function %q", token.Literal)
		}

		args, _ := token.Meta.([]fexpr.Token)
		return fn(func(argToken fexpr.Token) (*ResolverResult, error) {
			return resolveToken(argToken, fieldResolver)
		}, args...)
	}

	return nil, fmt.Errorf("unsupported token type %q", token.Type)
}

// castToJSONB returns the expression of a value operand wrapped in to_jsonb(), or its identifier as it is for a
// JSON field or a column.
func castToJSONB(value *ResolverResult) string {
	if value.NoCoalesce {
		return value.Identifier
	}
	if len(value.Params) == 0 {
		switch value.Identifier {
		case "TRUE", "FALSE":
			return "to_jsonb(" + value.Identifier + ")"
		}
	}
	if strings.HasPrefix(value.Identifier, "{:") && strings.HasSuffix(value.Identifier, "}") && len(value.Params) == 1 {
		for _, v := range value.Params {
			switch v.(type) {
			case bool:
				return fmt.Sprintf("to_jsonb(%s::boolean)", value.Identifier)
			case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
				return fmt.Sprintf("to_jsonb(%s::numeric)", value.Identifier)
			}
		}
		return fmt.Sprintf("to_jsonb(%s::text)", value.Identifier)
	}
	return value.Identifier
}

// Resolves = and != expressions in an attempt to minimize the COALESCE
// usage and to gracefully handle null vs empty string normalizations.
//
// The expression `a = "" OR a is null` tends to perform better than
// `COALESCE(a, "") = ""` since the direct match can be accomplished
// with a seek while the COALESCE will induce a table scan.
func resolveEqualExpr(equal bool, left, right *ResolverResult) dbx.Expression {
	isLeftEmpty := isEmptyIdentifier(left) || (len(left.Params) == 1 && hasEmptyParamValue(left))
	isRightEmpty := isEmptyIdentifier(right) || (len(right.Params) == 1 && hasEmptyParamValue(right))

	// note: PostgreSQL doesn't support the SQLite "a IS b" null-safe comparison
	// between values, so "IS [NOT] DISTINCT FROM" is used instead
	equalOp := "="
	nullEqualOp := "IS NOT DISTINCT FROM"
	concatOp := "OR"
	nullExpr := "IS NULL"
	if !equal {
		equalOp = "!="
		nullEqualOp = "IS DISTINCT FROM"
		concatOp = "AND"
		nullExpr = "IS NOT NULL"
	}

	// no coalesce (eg. compare to a json field)
	// a IS NOT DISTINCT FROM b (when both are columns)
	// a != b (when one is a column and the other is a parameter value)
	// a IS DISTINCT FROM b (when both are columns and not equal)
	if left.NoCoalesce || right.NoCoalesce {
		// If one side has parameters (is a value), use = / != instead of the null-safe operators
		hasLeftParams := len(left.Params) > 0
		hasRightParams := len(right.Params) > 0
		var op string
		if equal {
			if hasLeftParams || hasRightParams {
				// Comparing JSON field to a value
				op = "="
			} else {
				// Comparing two JSON fields (columns)
				op = nullEqualOp
			}
		} else {
			if hasLeftParams || hasRightParams {
				// Comparing JSON field to a value
				op = "!="
			} else {
				// Comparing two JSON fields (columns)
				op = nullEqualOp
			}
		}

		// When comparing a JSON field (jsonb_path_query_first) to a parameter value,
		// we need to cast the parameter to JSONB to match types
		leftIdentifier := left.Identifier
		rightIdentifier := right.Identifier

		// Cast the value side to JSONB to match the JSON field (a number or a bool keeps its JSON type, so that
		// tags.even = true and tags.n = 4 match the JSON values true and 4, a string stays a JSON string)
		if right.NoCoalesce {
			leftIdentifier = castToJSONB(left)
		}
		if left.NoCoalesce {
			rightIdentifier = castToJSONB(right)
		}

		return dbx.NewExp(
			fmt.Sprintf("%s %s %s", leftIdentifier, op, rightIdentifier),
			mergeParams(left.Params, right.Params),
		)
	}

	// columns of the same non-text type (they can't be coalesced with an empty string)
	if left.Kind == right.Kind && left.Kind != KindUnknown && left.Kind != KindText {
		return dbx.NewExp(
			fmt.Sprintf("%s %s %s", left.Identifier, nullEqualOp, right.Identifier),
			mergeParams(left.Params, right.Params),
		)
	}

	// both operands are empty
	if isLeftEmpty && isRightEmpty {
		return dbx.NewExp(fmt.Sprintf("'' %s ''", equalOp), mergeParams(left.Params, right.Params))
	}

	// direct compare since at least one of the operands is known to be non-empty
	// eg. a = 'example'
	if isKnownNonEmptyIdentifier(left) || isKnownNonEmptyIdentifier(right) {
		leftIdentifier := left.Identifier
		if isLeftEmpty {
			leftIdentifier = "''"
		}
		rightIdentifier := right.Identifier
		if isRightEmpty {
			rightIdentifier = "''"
		}
		return dbx.NewExp(
			fmt.Sprintf("%s %s %s", leftIdentifier, equalOp, rightIdentifier),
			mergeParams(left.Params, right.Params),
		)
	}

	// "" = b OR b IS NULL
	// "" IS NOT b AND b IS NOT NULL
	if isLeftEmpty {
		return dbx.NewExp(
			fmt.Sprintf("('' %s %s %s %s %s)", equalOp, right.Identifier, concatOp, right.Identifier, nullExpr),
			mergeParams(left.Params, right.Params),
		)
	}

	// a = "" OR a IS NULL
	// a IS NOT "" AND a IS NOT NULL
	if isRightEmpty {
		return dbx.NewExp(
			fmt.Sprintf("(%s %s '' %s %s %s)", left.Identifier, equalOp, concatOp, left.Identifier, nullExpr),
			mergeParams(left.Params, right.Params),
		)
	}

	// fallback to a COALESCE comparison
	return dbx.NewExp(
		fmt.Sprintf(
			"COALESCE(%s, '') %s COALESCE(%s, '')",
			left.Identifier,
			equalOp,
			right.Identifier,
		),
		mergeParams(left.Params, right.Params),
	)
}

func hasEmptyParamValue(result *ResolverResult) bool {
	for _, p := range result.Params {
		switch v := p.(type) {
		case nil:
			return true
		case string:
			if v == "" {
				return true
			}
		}
	}

	return false
}

func isKnownNonEmptyIdentifier(result *ResolverResult) bool {
	switch strings.ToLower(result.Identifier) {
	case "false", `true`:
		return true
	}

	return len(result.Params) > 0 && !hasEmptyParamValue(result) && !isEmptyIdentifier(result)
}

func isEmptyIdentifier(result *ResolverResult) bool {
	switch strings.ToLower(result.Identifier) {
	case "", "null", "''", `""`, "``":
		return true
	default:
		return false
	}
}

func isAnyMatchOp(op fexpr.SignOp) bool {
	switch op {
	case
		fexpr.SignAnyEq,
		fexpr.SignAnyNeq,
		fexpr.SignAnyLike,
		fexpr.SignAnyNlike,
		fexpr.SignAnyLt,
		fexpr.SignAnyLte,
		fexpr.SignAnyGt,
		fexpr.SignAnyGte:
		return true
	}

	return false
}

// mergeParams returns new dbx.Params where each provided params item
// is merged in the order they are specified.
func mergeParams(params ...dbx.Params) dbx.Params {
	result := dbx.Params{}

	for _, p := range params {
		for k, v := range p {
			result[k] = v
		}
	}

	return result
}

// @todo consider adding support for custom single character wildcard
//
// wrapLikeParams wraps each provided param value string with `%`
// if the param doesn't contain an explicit wildcard (`%`) character already.
func wrapLikeParams(params dbx.Params) dbx.Params {
	result := dbx.Params{}

	for k, v := range params {
		vStr := cast.ToString(v)
		if !containsUnescapedChar(vStr, '%') {
			// note: this is done to minimize the breaking changes and to preserve the original autoescape behavior
			vStr = escapeUnescapedChars(vStr, '\\', '%', '_')
			vStr = "%" + vStr + "%"
		}
		result[k] = vStr
	}

	return result
}

func escapeUnescapedChars(str string, escapeChars ...rune) string {
	rs := []rune(str)
	total := len(rs)
	result := make([]rune, 0, total)

	var match bool

	for i := total - 1; i >= 0; i-- {
		if match {
			// check if already escaped
			if rs[i] != '\\' {
				result = append(result, '\\')
			}
			match = false
		} else {
			for _, ec := range escapeChars {
				if rs[i] == ec {
					match = true
					break
				}
			}
		}

		result = append(result, rs[i])

		// in case the matching char is at the beginning
		if i == 0 && match {
			result = append(result, '\\')
		}
	}

	// reverse
	for i, j := 0, len(result)-1; i < j; i, j = i+1, j-1 {
		result[i], result[j] = result[j], result[i]
	}

	return string(result)
}

func containsUnescapedChar(str string, ch rune) bool {
	var prev rune

	for _, c := range str {
		if c == ch && prev != '\\' {
			return true
		}

		if c == '\\' && prev == '\\' {
			prev = rune(0) // reset escape sequence
		} else {
			prev = c
		}
	}

	return false
}

// -------------------------------------------------------------------

var _ dbx.Expression = (*opExpr)(nil)

// opExpr defines an expression that contains a raw sql operator string.
type opExpr struct {
	op string
}

// Build converts the expression into a SQL fragment.
//
// Implements [dbx.Expression] interface.
func (e *opExpr) Build(db *dbx.DB, params dbx.Params) string {
	return e.op
}

// -------------------------------------------------------------------

var _ dbx.Expression = (*concatExpr)(nil)

// concatExpr defines an expression that concatenates multiple
// other expressions with a specified separator.
type concatExpr struct {
	separator string
	parts     []dbx.Expression
}

// Build converts the expression into a SQL fragment.
//
// Implements [dbx.Expression] interface.
func (e *concatExpr) Build(db *dbx.DB, params dbx.Params) string {
	if len(e.parts) == 0 {
		return ""
	}

	stringParts := make([]string, 0, len(e.parts))

	for _, p := range e.parts {
		if p == nil {
			continue
		}

		if sql := p.Build(db, params); sql != "" {
			stringParts = append(stringParts, sql)
		}
	}

	// skip extra parenthesis for single concat expression
	if len(stringParts) == 1 &&
		// check for already concatenated raw/plain expressions
		!strings.Contains(strings.ToUpper(stringParts[0]), " AND ") &&
		!strings.Contains(strings.ToUpper(stringParts[0]), " OR ") {
		return stringParts[0]
	}

	return "(" + strings.Join(stringParts, e.separator) + ")"
}

// -------------------------------------------------------------------

var _ dbx.Expression = (*manyVsManyExpr)(nil)

// manyVsManyExpr constructs a multi-match many<->many db where expression.
//
// Expects leftSubQuery and rightSubQuery to return a subquery with a
// single "multiMatchValue" column.
type manyVsManyExpr struct {
	left  *ResolverResult
	right *ResolverResult
	op    fexpr.SignOp
}

// Build converts the expression into a SQL fragment.
//
// Implements [dbx.Expression] interface.
func (e *manyVsManyExpr) Build(db *dbx.DB, params dbx.Params) string {
	if e.left.MultiMatchSubQuery == nil || e.right.MultiMatchSubQuery == nil {
		return "0=1"
	}

	lAlias := "__ml" + security.PseudorandomString(8)
	rAlias := "__mr" + security.PseudorandomString(8)

	whereExpr, buildErr := buildResolversExpr(
		&ResolverResult{
			NoCoalesce: e.left.NoCoalesce,
			Kind:       e.left.Kind,
			Identifier: "[[" + lAlias + ".multiMatchValue]]",
		},
		e.op,
		&ResolverResult{
			NoCoalesce: e.right.NoCoalesce,
			Kind:       e.right.Kind,
			Identifier: "[[" + rAlias + ".multiMatchValue]]",
			// note: the AfterBuild needs to be handled only once and it
			// doesn't matter whether it is applied on the left or right subquery operand
			AfterBuild: dbx.Not, // inverse for the not-exist expression
		},
	)

	if buildErr != nil {
		return "0=1"
	}

	return fmt.Sprintf(
		"NOT EXISTS (SELECT 1 FROM (%s) {{%s}} LEFT JOIN (%s) {{%s}} ON TRUE WHERE %s)",
		e.left.MultiMatchSubQuery.Build(db, params),
		lAlias,
		e.right.MultiMatchSubQuery.Build(db, params),
		rAlias,
		whereExpr.Build(db, params),
	)
}

// -------------------------------------------------------------------

var _ dbx.Expression = (*manyVsOneExpr)(nil)

// manyVsOneExpr constructs a multi-match many<->one db where expression.
//
// Expects subQuery to return a subquery with a single "multiMatchValue" column.
//
// You can set inverse=false to reverse the condition sides (aka. one<->many).
type manyVsOneExpr struct {
	otherOperand *ResolverResult
	subQuery     dbx.Expression
	op           fexpr.SignOp
	inverse      bool
	noCoalesce   bool
	kind         ValueKind
}

// Build converts the expression into a SQL fragment.
//
// Implements [dbx.Expression] interface.
func (e *manyVsOneExpr) Build(db *dbx.DB, params dbx.Params) string {
	if e.subQuery == nil {
		return "0=1"
	}

	alias := "__sm" + security.PseudorandomString(8)

	r1 := &ResolverResult{
		NoCoalesce: e.noCoalesce,
		Kind:       e.kind,
		Identifier: "[[" + alias + ".multiMatchValue]]",
		AfterBuild: dbx.Not, // inverse for the not-exist expression
	}

	r2 := &ResolverResult{
		Identifier: e.otherOperand.Identifier,
		Params:     e.otherOperand.Params,
		Kind:       e.otherOperand.Kind,
		NoCoalesce: e.otherOperand.NoCoalesce && e.otherOperand.Kind == KindJSON,
	}

	var whereExpr dbx.Expression
	var buildErr error

	if e.inverse {
		whereExpr, buildErr = buildResolversExpr(r2, e.op, r1)
	} else {
		whereExpr, buildErr = buildResolversExpr(r1, e.op, r2)
	}

	if buildErr != nil {
		return "0=1"
	}

	return fmt.Sprintf(
		"NOT EXISTS (SELECT 1 FROM (%s) {{%s}} WHERE %s)",
		e.subQuery.Build(db, params),
		alias,
		whereExpr.Build(db, params),
	)
}
