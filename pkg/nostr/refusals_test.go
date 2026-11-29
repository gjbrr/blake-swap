package nostr

import (
	"errors"
	"strings"
	"testing"
)

// TestRefusalsCarryTheRelaysOwnWords: a policy refusal, an authentication demand and a dead
// socket all used to read "no relay accepted the event", which is the same sentence for
// three different fixes.
func TestRefusalsCarryTheRelaysOwnWords(t *testing.T) {
	report := Report{Relays: []RelayResult{
		{Relay: "ws://relay-a", Message: []any{"OK", "id", false, "blocked: this key may not publish this kind"}},
		{Relay: "ws://relay-b", AuthRequired: true},
		{Relay: "ws://relay-c", Err: errors.New("dial tcp: connection refused")},
		{Relay: "ws://relay-d", Accepted: true},
	}}

	got := report.Refusals()

	for _, want := range []string{
		"relay-a (blocked: this key may not publish this kind)",
		"relay-b (asked for authentication)",
		"relay-c (dial tcp: connection refused)",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("refusals = %q, want it to contain %q", got, want)
		}
	}

	if strings.Contains(got, "relay-d") {
		t.Fatalf("refusals named a relay that accepted: %q", got)
	}
}
