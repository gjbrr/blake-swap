package marketflow

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/gjbrr/blake-swap/pkg/event"
)

// TestLivePythonLegacyMatch is the regression for the live Start9/Smesh swap.
//
// The Python side signs its market events directly with the identity, so its
// match carries no identity proof and no `p` tag for the maker. The offer and the
// take parsed, the match did not, and the book reported no verified match.
func TestLivePythonLegacyMatch(t *testing.T) {
	raw, err := os.ReadFile("testdata/python_legacy_match.json")

	if err != nil {
		t.Fatal(err)
	}

	var bundle struct {
		Offer event.Event `json:"offer"`
		Take  event.Event `json:"take"`
		Match event.Event `json:"match"`
	}

	if err := json.Unmarshal(raw, &bundle); err != nil {
		t.Fatal(err)
	}

	now := time.Unix(bundle.Match.CreatedAt, 0)

	parsed, err := ParseMatch(bundle.Match, bundle.Offer, bundle.Take, now)

	if err != nil {
		t.Fatalf("legacy match refused: %v", err)
	}

	if parsed.SwapID != "2b38cf288e8e" {
		t.Fatalf("swap id = %q", parsed.SwapID)
	}

	if parsed.MakerIdentity != bundle.Offer.Pubkey {
		t.Fatalf("maker identity = %q, want the signer %q", parsed.MakerIdentity, bundle.Offer.Pubkey)
	}

	if parsed.Taker != bundle.Take.Pubkey {
		t.Fatalf("taker = %q, want %q", parsed.Taker, bundle.Take.Pubkey)
	}

	if parsed.OfferID != bundle.Offer.ID || parsed.TakeID != bundle.Take.ID {
		t.Fatalf("binding = %s/%s", parsed.OfferID, parsed.TakeID)
	}

	if parsed.BTCSats != 9000 {
		t.Fatalf("btc sats = %d", parsed.BTCSats)
	}

	found := MatchesFor(
		bundle.Take.Pubkey,
		[]event.Event{bundle.Offer, bundle.Take, bundle.Match},
		now,
	)

	if len(found) != 1 {
		t.Fatalf("verified matches = %d, want 1", len(found))
	}

	// The exception is bounded by the shape, not just by the missing tag.
	if legacyMatchAuthor(event.Event{Kind: event.KindMarketMatch, Pubkey: bundle.Match.Pubkey}, false, bundle.Match.Pubkey) {
		t.Fatal("a v2 kind was accepted as a legacy match")
	}

	if legacyMatchAuthor(event.Event{Kind: event.KindTextNote, Pubkey: bundle.Match.Pubkey}, true, bundle.Match.Pubkey) {
		t.Fatal("an event carrying a proof was accepted as a legacy match")
	}
}
