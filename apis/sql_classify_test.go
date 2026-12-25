package apis

import "testing"

func TestShouldQueryReturnRows(t *testing.T) {
	for query, want := range map[string]bool{
		"select 1":                              true,
		"-- note\nselect 3":                     true,
		"/* note */ (select 3)":                 true,
		"update t set a='returning'":            false,
		"delete from t -- returning nothing":    false,
		"insert into t values (1) returning id": true,
	} {
		if got := shouldQueryReturnRows(query); got != want {
			t.Errorf("shouldQueryReturnRows(%q) = %v, want %v", query, got, want)
		}
	}
}
