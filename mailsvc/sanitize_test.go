package mailsvc

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestParseStorableValues(t *testing.T) {
	raw := "From: a@example.com\r\nTo: b@example.com\r\nSubject: =?utf-8?q?a=00b=FF?= \xe9\r\n\r\nbody\x00 text \xe9\r\n"

	p, err := Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}

	for _, value := range []string{p.Subject, p.Text} {
		if !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			t.Fatalf("not storable: %q", value)
		}
	}
}
