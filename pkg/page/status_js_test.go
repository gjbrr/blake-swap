//go:build js && wasm

package page

import "testing"

// TestBackgroundCommandsDoNotTakeTheVeil: housekeeping must not stop the operator
// typing into the next field, and work they started must. The classification is a
// list of names, so a rename that missed it is a veil over the wrong command.
func TestBackgroundCommandsDoNotTakeTheVeil(t *testing.T) {
	for _, name := range []string{
		"engine.status", "engine.dashboard", "head.sync", "market.list",
		"ui.get", "state.get", "proxy.status",
	} {
		if !backgroundCommand(name) {
			t.Fatalf("%s is housekeeping", name)
		}
	}

	for _, name := range []string{
		"vault.unlock", "vault.create", "head.configure",
		"engine.fund-blake", "engine.claim-btc", "market.take",
	} {
		if backgroundCommand(name) {
			t.Fatalf("%s takes the veil", name)
		}
	}
}
