package mailsvc

import "testing"

func TestReservedMatcher(t *testing.T) {
	m := NewReservedMatcher([]string{"admin", "support@example.com", "*bosbase*", "ceo*", "*-team"})
	for _, a := range []string{"admin@x.com", "ADMIN@x.com", "adm.in@x.com", "admin2@x.com", "a_d-min@x.com", "admin+news@x.com", "support@x.com",
		"mybosbase@x.com", "bosbase.help@x.com", "ceo@x.com", "ceo.office@x.com", "red-team@x.com", "admin"} {
		if !m.Reserved(a) {
			t.Errorf("%s should be reserved", a)
		}
	}
	for _, a := range []string{"alice@x.com", "administrate@x.com", "teamwork@x.com", "ceremony@x.com", "bob.smith@x.com", "x"} {
		if m.Reserved(a) {
			t.Errorf("%s should be allowed", a)
		}
	}
	if (&ReservedMatcher{}).Reserved("admin@x.com") {
		t.Error("an empty list reserves nothing")
	}
}
