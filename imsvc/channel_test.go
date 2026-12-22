package imsvc

import (
	"errors"
	"strings"
	"testing"
)

func TestCleanSlug(t *testing.T) {
	good := map[string]string{"news": "news", " News-1 ": "news-1", "a.b_c-d": "a.b_c-d", "u-01a29971-be34": "u-01a29971-be34"}
	for in, want := range good {
		if got, err := cleanSlug(in); err != nil || got != want {
			t.Errorf("cleanSlug(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "ab", "-news", ".news", "a b", "news/..", "news!", "é-news", strings.Repeat("a", 65)} {
		if _, err := cleanSlug(in); err == nil {
			t.Errorf("cleanSlug(%q) accepted", in)
		}
	}
}

func TestLikePattern(t *testing.T) {
	if got := likePattern(` 100%_a\b `); got != `%100\%\_a\\b%` {
		t.Errorf("likePattern escaped to %q", got)
	}
}

func TestIsUniqueViolation(t *testing.T) {
	if !isUniqueViolation(errors.New(`ERROR: duplicate key value violates unique constraint "x" (SQLSTATE 23505)`)) || isUniqueViolation(errors.New("boom")) || isUniqueViolation(nil) {
		t.Error("isUniqueViolation does not tell the duplicates from the other errors")
	}
}

func TestRandomHex(t *testing.T) {
	a, b := randomHex(16), randomHex(16)
	if len(a) != 32 || a == b {
		t.Errorf("randomHex = %q, %q", a, b)
	}
}
