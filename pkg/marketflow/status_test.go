package marketflow

import (
	"strings"
	"testing"
	"time"

	"github.com/gjbrr/blake-swap/pkg/amount"
	"github.com/gjbrr/blake-swap/pkg/event"
	"github.com/gjbrr/blake-swap/pkg/keys"
	"github.com/gjbrr/blake-swap/pkg/market"
	"github.com/gjbrr/blake-swap/pkg/nostr"
)

// TestASwapStateIsNotAListingState: the `s` tag is a closed vocabulary. A swap state in it is the
// specific mistake worth naming, because the two words describe different objects and a reader
// that accepted one for the other would advertise a settled trade.
func TestASwapStateIsNotAListingState(t *testing.T) {
	built, _, err := BuildOffer(maker(t), BuildOfferOptions{
		BlakeAmount: amount.Blake(1_000_000), BTCSats: 25_000, Minutes: 30,
		Direction: market.BlakeForBTC, CreatedAt: 1_700_000_000,
		DealID: "0123456789ab", Nonce: "8899aabbccddeeff",
	})

	if err != nil {
		t.Fatal(err)
	}

	forged := built

	forged.Tags = make([][]string, len(built.Tags))

	for i, tag := range built.Tags {
		forged.Tags[i] = append([]string(nil), tag...)

		if tag[0] == event.TagStatus {
			forged.Tags[i][1] = "BLAKE_FUNDED"
		}
	}

	dealID, _ := built.TagValue("d")

	if err := event.Sign(&forged, listingKeyOrFail(t, maker(t), dealID)); err != nil {
		t.Fatal(err)
	}

	if _, err := ParseOffer(forged, time.Unix(1_700_000_100, 0)); err == nil {
		t.Fatal("an offer whose status is a swap state was accepted")
	}
}

// TestDeriveStatePrefersTheStatusTag: when a listing carries a status, that status is the answer,
// even with no take, match or cancellation in evidence. A maker that publishes a listing already
// marked success has said the trade is over in the only signed place it can say it without
// replacing the listing its counterparty's take names.
func TestDeriveStatePrefersTheStatusTag(t *testing.T) {
	const published = int64(1_700_000_000)

	built, _, err := BuildOffer(maker(t), BuildOfferOptions{
		BlakeAmount: amount.Blake(1_000_000), BTCSats: 25_000, Minutes: 30,
		Direction: market.BlakeForBTC, CreatedAt: published,
		Status: market.StatusSuccess,
	})

	if err != nil {
		t.Fatal(err)
	}

	derived, err := DeriveState(built, nil, published+60)

	if err != nil {
		t.Fatal(err)
	}

	if derived.State != market.StatusSuccess {
		t.Fatalf("state = %s, want success from the signed tag", derived.State)
	}
}

// TestBookAgesByPublishedAt: published_at is what the book sorts by, so a listing that is
// re-advertised with a newer created_at does not climb above one first published later.
func TestBookAgesByPublishedAt(t *testing.T) {
	const first = int64(1_700_000_000)

	oldKey := maker(t)

	stranger, err := nostr.NewKey(strings.Repeat("22", 32))

	if err != nil {
		t.Fatal(err)
	}

	//
	// The old listing is published first and carries that age; the stranger's is published
	// later and carries a later one. Sorting by created_at alone would agree here, which is
	// why the old listing's event time is set later than its published_at: the age must win.
	//
	old, _, err := BuildOffer(oldKey, BuildOfferOptions{
		BlakeAmount: amount.Blake(1_000_000), BTCSats: 25_000, Minutes: 30,
		Direction: market.BlakeForBTC, CreatedAt: first + 1000, PublishedAt: first,
	})

	if err != nil {
		t.Fatal(err)
	}

	newer, _, err := BuildOffer(stranger, BuildOfferOptions{
		BlakeAmount: amount.Blake(2_000_000), BTCSats: 50_000, Minutes: 30,
		Direction: market.BTCForBlake, CreatedAt: first + 500,
	})

	if err != nil {
		t.Fatal(err)
	}

	entries, err := Book([]event.Event{old, newer}, time.Unix(first+1001, 0))

	if err != nil {
		t.Fatal(err)
	}

	if len(entries) != 2 {
		t.Fatalf("%d entries, want two", len(entries))
	}

	if entries[0].EventID() != newer.ID {
		t.Fatalf("first entry is %s, want the listing first published later (%s)",
			entries[0].EventID(), newer.ID)
	}
}

// listingKeyOrFail derives the key that signs one listing.
func listingKeyOrFail(t *testing.T, identity *nostr.Key, dealID string) *keys.Key {
	t.Helper()

	listing, err := keys.ListingKey(identity.Secret, dealID)

	if err != nil {
		t.Fatal(err)
	}

	return listing
}
