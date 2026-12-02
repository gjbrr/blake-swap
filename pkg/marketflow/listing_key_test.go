package marketflow

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gjbrr/blake-swap/pkg/amount"
	"github.com/gjbrr/blake-swap/pkg/event"
	"github.com/gjbrr/blake-swap/pkg/keys"
	"github.com/gjbrr/blake-swap/pkg/market"
	"github.com/gjbrr/blake-swap/pkg/nostr"
)

// TestTwoListingsByOneMerchantShareNoKey: the relay's view of the book is one key per
// listing, and nothing in either event names the identity behind them. That is the whole
// point of a per-listing key: two offers by one person must not be linkable from transport
// evidence alone.
func TestTwoListingsByOneMerchantShareNoKey(t *testing.T) {
	key := maker(t)

	first, _, err := BuildOffer(key, BuildOfferOptions{
		BlakeAmount: amount.Blake(1_000_000), BTCSats: 25_000, Minutes: 30,
		Direction: market.BlakeForBTC, CreatedAt: 1_700_000_000,
	})

	if err != nil {
		t.Fatal(err)
	}

	second, _, err := BuildOffer(key, BuildOfferOptions{
		BlakeAmount: amount.Blake(2_000_000), BTCSats: 50_000, Minutes: 30,
		Direction: market.BlakeForBTC, CreatedAt: 1_700_000_100,
	})

	if err != nil {
		t.Fatal(err)
	}

	if first.Pubkey == second.Pubkey {
		t.Fatalf("two listings were signed by one key: %s", first.Pubkey)
	}

	for _, built := range []event.Event{first, second} {
		if built.Pubkey == key.Public {
			t.Fatalf("a listing was signed by the identity itself: %s", built.ID)
		}

		if strings.Contains(built.Content, key.Public) {
			t.Fatalf("the listing's content names the identity: %s", built.Content)
		}
	}
}

// TestTheMerchantRecognisesItsOwnListings: the maker re-derives the key for each listing,
// so "mine" is answered from the signed events without a stored list and without publishing
// anything that would let a relay answer it too.
func TestTheMerchantRecognisesItsOwnListings(t *testing.T) {
	key := maker(t)

	stranger, err := nostr.NewKey(strings.Repeat("22", 32))

	if err != nil {
		t.Fatal(err)
	}

	built, _, err := BuildOffer(key, BuildOfferOptions{
		BlakeAmount: amount.Blake(1_000_000), BTCSats: 25_000, Minutes: 30,
		Direction: market.BlakeForBTC, CreatedAt: 1_700_000_000,
	})

	if err != nil {
		t.Fatal(err)
	}

	listed, err := ParseOffer(built, time.Unix(1_700_000_100, 0))

	if err != nil {
		t.Fatal(err)
	}

	if !listed.OwnedBy(key) {
		t.Fatal("the merchant did not recognise its own listing")
	}

	if listed.OwnedBy(stranger) {
		t.Fatal("a stranger recognised the merchant's listing as its own")
	}
}

// TestTheMatchRevealsTheIdentity: the identity is bound to the listing key by a signature
// over the exact match, and the taker learns it from the event that commits the maker to the
// trade.
func TestTheMatchRevealsTheIdentity(t *testing.T) {
	f := buildMatchFixture(t)
	built := buildMatch(t, f)

	parsed, err := ParseMatch(built, f.offerEvent, f.takeEvent, time.Unix(1_700_000_400, 0))

	if err != nil {
		t.Fatal(err)
	}

	if parsed.MakerIdentity != maker(t).Public {
		t.Fatalf("maker identity = %q, want %q", parsed.MakerIdentity, maker(t).Public)
	}

	if parsed.Maker != built.Pubkey {
		t.Fatalf("maker listing key = %q, event author = %q", parsed.Maker, built.Pubkey)
	}

	if parsed.MakerIdentity == parsed.Maker {
		t.Fatal("the match names the listing key as its own identity")
	}
}

// TestAProofForAnotherListingKeyIsRefused: the proof signs the key that will sign the event,
// so a valid proof for a different listing cannot be grafted onto this one.
func TestAProofForAnotherListingKeyIsRefused(t *testing.T) {
	f := buildMatchFixture(t)
	built := buildMatch(t, f)

	var message map[string]any

	if err := json.Unmarshal([]byte(built.Content), &message); err != nil {
		t.Fatal(err)
	}

	delete(message, "identity")

	covered, err := event.CanonicalJSON(message)

	if err != nil {
		t.Fatal(err)
	}

	//
	// A proof that is valid, but for a different key: the message it covers names another
	// signer, which is what the binding to the event author prevents.
	//
	proof, err := signIdentityProof(maker(t), strings.Repeat("ab", 32), covered)

	if err != nil {
		t.Fatal(err)
	}

	message["identity"] = proof

	content, err := event.CanonicalJSON(message)

	if err != nil {
		t.Fatal(err)
	}

	grafted := built
	grafted.Content = string(content)

	if err := event.Sign(&grafted, listingKeyOrFail(t, maker(t), f.offer.DealID)); err != nil {
		t.Fatal(err)
	}

	if _, err := ParseMatch(grafted, f.offerEvent, f.takeEvent, time.Unix(1_700_000_400, 0)); err == nil {
		t.Fatal("a proof bound to another listing key was accepted")
	}
}

// TestAnOfferClaimingAnIdentityIsRefused: a listing proves its maker by signing a match, not
// by publishing a name, so the field is refused rather than carried around unverified.
func TestAnOfferClaimingAnIdentityIsRefused(t *testing.T) {
	key := maker(t)

	built, _, err := BuildOffer(key, BuildOfferOptions{
		BlakeAmount: amount.Blake(1_000_000), BTCSats: 25_000, Minutes: 30,
		Direction: market.BlakeForBTC, CreatedAt: 1_700_000_000,
	})

	if err != nil {
		t.Fatal(err)
	}

	var message map[string]any

	if err := json.Unmarshal([]byte(built.Content), &message); err != nil {
		t.Fatal(err)
	}

	message["identity"] = map[string]any{"pubkey": key.Public, "sig": strings.Repeat("00", 64)}

	content, err := event.CanonicalJSON(message)

	if err != nil {
		t.Fatal(err)
	}

	forged := built
	forged.Content = string(content)

	dealID, _ := built.TagValue("d")

	if err := event.Sign(&forged, listingKeyOrFail(t, key, dealID)); err != nil {
		t.Fatal(err)
	}

	if _, err := ParseOffer(forged, time.Unix(1_700_000_100, 0)); err == nil {
		t.Fatal("a listing carrying an identity claim was accepted")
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

// TestAPublishedListingCarriesTheFirstContactWork: what this client publishes has the work the
// relay's rule asks for, and it still parses as the same message.
func TestAPublishedListingCarriesTheFirstContactWork(t *testing.T) {
	built, _, err := BuildOffer(maker(t), BuildOfferOptions{
		BlakeAmount: amount.Blake(1_000_000), BTCSats: 25_000, Minutes: 30,
		Direction: market.BlakeForBTC, CreatedAt: 1_700_000_000,
		PowBits: FirstContactDifficulty,
	})

	if err != nil {
		t.Fatal(err)
	}

	if work := event.Difficulty(built); work < FirstContactDifficulty {
		t.Fatalf("the listing carries %d bits, want %d", work, FirstContactDifficulty)
	}

	listed, err := ParseOffer(built, time.Unix(1_700_000_100, 0))

	if err != nil {
		t.Fatalf("a mined listing did not parse: %v", err)
	}

	take, _, err := BuildTake(taker(t), BuildTakeOptions{
		Offer: *listed, CreatedAt: 1_700_000_200, PowBits: FirstContactDifficulty,
	})

	if err != nil {
		t.Fatal(err)
	}

	if work := event.Difficulty(take); work < FirstContactDifficulty {
		t.Fatalf("the take carries %d bits, want %d", work, FirstContactDifficulty)
	}

	if _, err := ParseTake(take, time.Unix(1_700_000_300, 0)); err != nil {
		t.Fatalf("a mined take did not parse: %v", err)
	}
}
