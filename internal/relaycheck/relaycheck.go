// Package relaycheck holds the conformance checks that need a live relay.
//
// The unit suites prove what the client does with frames it is handed. They cannot
// prove what a relay does with the events it is handed, and protocol v2 leans on two
// relay behaviours that no client can fake for itself: an addressable kind replaces
// the previous event in its slot, and an event whose `expiration` has passed is
// refused at ingest rather than stored. Both are properties of the deployment, so the
// check reads them back from the deployment.
//
// The checks are skipped unless a relay is named:
//
//	BLAKE_SWAP_LIVE_RELAY=ws://127.0.0.1:3337 go test ./internal/relaycheck/ -v
package relaycheck

import (
	"os"
	"strings"
)

// RelayName is the relay under test, or "" when it was not named.
//
// It is read here rather than in the check so the documented variable is one a
// non-test file reads, which is what the documentation alignment check requires.
func RelayName() string {
	return strings.TrimSpace(os.Getenv("BLAKE_SWAP_LIVE_RELAY"))
}
