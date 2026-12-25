package apis

import "testing"

func TestNodeUnmodified(t *testing.T) {
	base := map[string]any{"title": "a", "removed": "x"}

	added := map[string]any{"title": "a", "text": "", "list": []any{}, "point": map[string]any{"lon": 0.0, "lat": 0.0}, "none": nil}
	if !nodeUnmodified(added, base) {
		t.Fatal("empty added fields and removed fields aren't local edits")
	}

	for name, mine := range map[string]map[string]any{
		"changed value": {"title": "b"},
		"filled field":  {"title": "a", "point": map[string]any{"lon": 1.0, "lat": 0.0}},
	} {
		if nodeUnmodified(mine, base) {
			t.Fatalf("%s: expected a local edit", name)
		}
	}
}
