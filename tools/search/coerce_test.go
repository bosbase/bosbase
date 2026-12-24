package search

import (
	"errors"
	"strings"
	"testing"

	"dbx"
	"github.com/spf13/cast"
)

type typedResolver struct{}

func (typedResolver) UpdateQuery(*dbx.SelectQuery) error { return nil }

func (typedResolver) Resolve(field string) (*ResolverResult, error) {
	kinds := map[string]ValueKind{
		"text": KindText, "flag": KindBool, "num": KindNumber, "auto": KindTimestamp,
		"list": KindList, "json": KindJSON, "geo": KindOpaque,
	}
	kind, ok := kinds[field]
	if !ok {
		return nil, errUnknownTestField
	}
	return &ResolverResult{Identifier: "[[" + field + "]]", Kind: kind, NoCoalesce: kind == KindJSON}, nil
}

var errUnknownTestField = errors.New("unknown field")

func TestFilterTypedColumns(t *testing.T) {
	scenarios := []struct {
		filter   string
		contains []string
	}{
		{`flag = true`, []string{`"flag" = TRUE`}},
		{`flag != "false"`, []string{`"flag" != FALSE`}},
		{`flag = 1`, []string{`"flag" = TRUE`}},
		{`flag = "abc"`, []string{`("flag")::text = 'abc'`}},
		{`flag = null`, []string{`("flag")::text`}},
		{`flag = flag`, []string{`"flag" IS NOT DISTINCT FROM "flag"`}},
		{`num = "5"`, []string{`"num" = '5'`}},
		{`num = ""`, []string{`("num")::text`}},
		{`num ~ 1`, []string{`("num")::text LIKE '%1%'`}},
		{`auto > "2026-01-02"`, []string{`"auto" > '2026-01-02'`}},
		{`auto ~ "2026"`, []string{`to_char(`, `LIKE '%2026%'`}},
		{`list ~ "a"`, []string{`("list")::text LIKE '%a%'`}},
		{`list ?= "a"`, []string{`EXISTS (SELECT 1 FROM jsonb_array_elements_text(`}},
		{`list = ""`, []string{`jsonb_array_length(COALESCE("list", '[]'::jsonb)) = 0`}},
		{`text = 1`, []string{`"text" = '1'`}},
		{`text = "a"`, []string{`"text" = 'a'`}},
		{`json ~ "a"`, []string{`("json" #>> '{}') LIKE '%a%'`}},
		{`json = null`, []string{`COALESCE("json", 'null'::jsonb) = 'null'::jsonb`}},
		{`json > "a"`, []string{`to_jsonb(`}},
		{`geo != ""`, []string{`("geo")::text`}},
		{`num = null && true = 1`, []string{`TRUE = TRUE`}},
	}

	db := dbx.NewFromDB(nil, "pgx")

	for _, s := range scenarios {
		t.Run(s.filter, func(t *testing.T) {
			expr, err := FilterData(s.filter).BuildExpr(typedResolver{})
			if err != nil {
				t.Fatal(err)
			}

			params := dbx.Params{}
			sql := expr.Build(db, params)
			for name, value := range params {
				sql = strings.ReplaceAll(sql, "{:"+name+"}", "'"+cast.ToString(value)+"'")
			}
			sql = strings.NewReplacer("[[", `"`, "]]", `"`).Replace(sql)

			for _, part := range s.contains {
				if !strings.Contains(sql, part) {
					t.Fatalf("Expected %q in\n%s", part, sql)
				}
			}
		})
	}
}
