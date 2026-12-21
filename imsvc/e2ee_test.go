package imsvc

import (
	"encoding/base64"
	"strings"
	"testing"
)

func b64(n int) string { return base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", n))) }

func TestValidBase64(t *testing.T) {
	for _, ok := range []string{b64(32), base64.RawURLEncoding.EncodeToString([]byte("abc")), base64.RawStdEncoding.EncodeToString([]byte("ab"))} {
		if !validBase64(ok, maxKeyChars) {
			t.Errorf("%q must be valid", ok)
		}
	}
	for _, bad := range []string{"", "not base64 !!", strings.Repeat("A", maxKeyChars+4)} {
		if validBase64(bad, maxKeyChars) {
			t.Errorf("%q must be refused", bad[:min(len(bad), 12)])
		}
	}
}

func TestValidateEnvelope(t *testing.T) {
	good := `{"v":1,"alg":"signal","sender":3,"keys":[{"device":7,"type":"prekey","data":"` + b64(40) + `"},{"device":8,"type":"msg","data":"` + b64(40) + `"}],"payload":"` + b64(10) + `"}`
	if err := ValidateEnvelope(good); err != nil {
		t.Fatalf("a valid envelope was refused: %v", err)
	}
	bad := map[string]string{
		"plaintext":       "hello",
		"json but not it": `{"hello":"world"}`,
		"wrong version":   `{"v":2,"sender":1,"keys":[{"device":1,"type":"msg","data":"` + b64(8) + `"}]}`,
		"no sender":       `{"v":1,"keys":[{"device":1,"type":"msg","data":"` + b64(8) + `"}]}`,
		"no keys":         `{"v":1,"sender":1,"keys":[]}`,
		"bad type":        `{"v":1,"sender":1,"keys":[{"device":1,"type":"plain","data":"` + b64(8) + `"}]}`,
		"bad data":        `{"v":1,"sender":1,"keys":[{"device":1,"type":"msg","data":"hello world"}]}`,
		"bad device":      `{"v":1,"sender":1,"keys":[{"device":0,"type":"msg","data":"` + b64(8) + `"}]}`,
		"bad payload":     `{"v":1,"sender":1,"payload":"not base64!","keys":[{"device":1,"type":"msg","data":"` + b64(8) + `"}]}`,
	}
	for name, body := range bad {
		err := ValidateEnvelope(body)
		e, ok := AsError(err)
		if err == nil || !ok || e.Kind != ErrBadRequest {
			t.Errorf("%s: must be refused with a bad request, got %v", name, err)
		}
	}
}

func TestValidatePreKeys(t *testing.T) {
	if err := validatePreKeys([]PreKey{{1, b64(32)}, {2, b64(32)}}); err != nil {
		t.Fatal(err)
	}
	if validatePreKeys([]PreKey{{1, b64(32)}, {1, b64(32)}}) == nil {
		t.Error("duplicate ids must be refused")
	}
	if validatePreKeys([]PreKey{{1, "%%%"}}) == nil {
		t.Error("a key that is not base64 must be refused")
	}
	if validatePreKeys([]PreKey{{-1, b64(32)}}) == nil {
		t.Error("a negative id must be refused")
	}
	many := make([]PreKey, MaxPreKeysPerUpload+1)
	for i := range many {
		many[i] = PreKey{i, b64(32)}
	}
	if validatePreKeys(many) == nil {
		t.Error("too many prekeys in one request must be refused")
	}
}
