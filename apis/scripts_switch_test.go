package apis

import (
	"testing"

	"github.com/bosbase/bosbase-enterprise/core"
)

func TestRequireWasmEnabled(t *testing.T) {
	for _, value := range []string{"", "false", "1"} {
		t.Setenv("WASM_ENABLE", value)
		if requireWasmEnabled(&core.RequestEvent{}) == nil {
			t.Fatalf("WASM_ENABLE=%q must refuse the request", value)
		}
	}
	t.Setenv("WASM_ENABLE", "true")
	if err := requireWasmEnabled(&core.RequestEvent{}); err != nil {
		t.Fatal(err)
	}
}

func TestRequireFunctionsEnabled(t *testing.T) {
	for value, want := range map[string]bool{"": false, "false": false, "0": false, "true": true, "TRUE": true, "1": true, "on": true} {
		t.Setenv("FUNCTIONS_ENABLE", value)
		if functionsEnabled() != want {
			t.Fatalf("FUNCTIONS_ENABLE=%q: expected %v", value, want)
		}
		if !want && requireFunctionsEnabled(&core.RequestEvent{}) == nil {
			t.Fatalf("FUNCTIONS_ENABLE=%q must refuse the request", value)
		}
	}
}
