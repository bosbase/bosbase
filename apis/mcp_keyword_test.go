package apis

import (
	"slices"
	"testing"
)

func TestMcpKeywordTerms(t *testing.T) {
	scenarios := map[string][]string{
		"what coffee does the user like": {"coffee"},
		"Espresso, without milk!":        {"espresso", "without", "milk"},
		"用户不能吃什么":                        {"不能", "能吃"},
		"买车":                             {"买车", "~买车"},
		"部署 server":                      {"部署", "~部署", "server"},
		"क्रिकेट पसंद":                   {"क्रिकेट", "पसंद"},
		"的 a ?":                          {},
	}

	for query, expected := range scenarios {
		got := []string{}
		for _, term := range mcpKeywordTerms(query) {
			if term.loose {
				got = append(got, "~"+term.text)
			} else {
				got = append(got, term.text)
			}
		}
		if !slices.Equal(got, expected) {
			t.Errorf("%q: expected %v, got %v", query, expected, got)
		}
	}
}
