package apis

import (
	"strings"
	"testing"
)

func TestMcpSetDescription(t *testing.T) {
	original := map[string]any{"kind": "fact"}

	with := mcpSetDescription(original, "  a\n  short   summary ")
	if with["description"] != "a short summary" || with["kind"] != "fact" {
		t.Fatalf("unexpected metadata %v", with)
	}
	if _, ok := original["description"]; ok {
		t.Fatal("the original metadata was modified")
	}
	if _, ok := mcpSetDescription(with, "")["description"]; ok {
		t.Fatal("an empty description should remove it")
	}
	if long := mcpCleanDescription(strings.Repeat("x", 500)); len([]rune(long)) != mcpDescriptionMaxLength {
		t.Fatalf("description not truncated: %d", len(long))
	}
}
