package imsvc

import (
	"net"
	"testing"
)

func TestBlockedIP(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "::1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "0.0.0.0", "fe80::1", "fd00::1", "224.0.0.1"} {
		if !blockedIP(net.ParseIP(ip)) {
			t.Errorf("%s is not blocked", ip)
		}
	}
	for _, ip := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111", "100.128.0.1"} {
		if blockedIP(net.ParseIP(ip)) {
			t.Errorf("%s is blocked", ip)
		}
	}
	if !blockedIP(nil) {
		t.Error("an unparsable address must be blocked")
	}
	PushAllowPrivate = true
	defer func() { PushAllowPrivate = false }()
	if blockedIP(net.ParseIP("127.0.0.1")) {
		t.Error("PushAllowPrivate does not allow the loopback")
	}
}

func TestPushDialControl(t *testing.T) {
	if err := pushDialControl("tcp", "169.254.169.254:80", nil); err == nil {
		t.Error("the metadata address can be dialed")
	}
	if err := pushDialControl("tcp", "93.184.216.34:443", nil); err != nil {
		t.Errorf("a public address is refused: %v", err)
	}
}

func TestShortEndpointHidesTheToken(t *testing.T) {
	got := shortEndpoint("https://fcm.googleapis.com/fcm/send/abcdefghijklmnopqrstuvwxyz0123456789")
	if got != "https://fcm.googleapis.com…456789" {
		t.Errorf("shortEndpoint = %q", got)
	}
}

func TestHeaderSafe(t *testing.T) {
	if got := headerSafe("Bob\r\nX-Evil: 1 é"); got == "" || containsAny(got, "\r\n") {
		t.Errorf("headerSafe = %q", got)
	}
}

func containsAny(s, chars string) bool {
	for _, c := range chars {
		for _, r := range s {
			if r == c {
				return true
			}
		}
	}
	return false
}

func TestPgArray(t *testing.T) {
	if got := pgArray([]string{"a", `b"c`}); got != `{"a","b\"c"}` {
		t.Errorf("pgArray = %s", got)
	}
}
