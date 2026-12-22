package apis

import "testing"

func TestMcpFuseRankings(t *testing.T) {
	row := func(id string, prio string) *mcpMemoryRow {
		return &mcpMemoryRow{Id: id, Metadata: `{"priority":` + prio + `}`}
	}
	a, b, c := row("a", "0"), row("b", "0"), row("c", "0")

	// found by both rankings beats found by one
	out := mcpFuseRankings([]*mcpMemoryRow{a, b}, []*mcpMemoryRow{c, b}, 10)
	if len(out) != 3 || out[0].Id != "b" {
		t.Fatalf("expected b first, got %v", out[0].Id)
	}
	if out[0].Score <= 0 || out[0].Score > 1.01 {
		t.Fatalf("score not normalised: %v", out[0].Score)
	}

	// the limit applies
	if got := mcpFuseRankings([]*mcpMemoryRow{a, b}, []*mcpMemoryRow{c}, 2); len(got) != 2 {
		t.Fatalf("limit not applied: %d", len(got))
	}

	// priority lifts a memory of almost the same score
	out = mcpFuseRankings(nil, []*mcpMemoryRow{{Id: "lo", Metadata: `{"priority":5}`, Score: 1}, {Id: "hi", Metadata: `{"priority":95}`, Score: 0.99}}, 10)
	if out[0].Id != "hi" {
		t.Fatalf("priority should lift hi, got %s", out[0].Id)
	}

	// a strict rule (-1) is boosted too
	if mcpRankBoost(&mcpMemoryRow{Metadata: `{"priority":-1}`}) <= 1 {
		t.Fatal("strict rule not boosted")
	}
}
