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

// offerAt builds one listing in a given state at a fixed time.
func offerAt(
	t *testing.T, key *nostr.Key, status market.Status, createdAt int64,
) ListedOffer {
	t.Helper()

	built, _, err := BuildOffer(key, BuildOfferOptions{
		BlakeAmount: amount.Blake(1_000_000),
		BTCSats:     25_000,
		Minutes:     30,
		Direction:   market.BlakeForBTC,
		Status:      status,
		CreatedAt:   createdAt,
		DealID:      "0123456789ab",
		Nonce:       "8899aabbccddeeff",
	})

	if err != nil {
		t.Fatal(err)
	}

	listed, err := ParseOffer(built, time.Unix(createdAt, 0))

	if err != nil {
		t.Fatalf("a %s listing did not parse: %v", status, err)
	}

	return *listed
}

// TestListingStatusTransitions: every edge the plan calls a transition is one the
// builder will sign, and each republished event carries the new state while keeping the
// terms, the slot, the age and the deadline.
func TestListingStatusTransitions(t *testing.T) {
	const published = int64(1_700_000_000)

	transitions := []struct {
		name     string
		from, to market.Status
		at       int64
	}{
		{"taken", market.StatusPending, market.StatusInProgress, published + 60},
		{"withdrawn", market.StatusPending, market.StatusCanceled, published + 60},
		// A listing runs out after its deadline, so the republish that reports it is
		// signed later than the terms it reports on.
		{"ran out", market.StatusPending, market.StatusExpired, published + 4000},
		{"settled", market.StatusInProgress, market.StatusSuccess, published + 600},
		{"deal failed", market.StatusInProgress, market.StatusCanceled, published + 600},
	}

	for _, transition := range transitions {
		t.Run(transition.name, func(t *testing.T) {
			key := maker(t)
			from := offerAt(t, key, transition.from, published)

			built, offer, err := RepublishOffer(key, RepublishOfferOptions{
				Offer:     from,
				Status:    transition.to,
				CreatedAt: transition.at,
			})

			if err != nil {
				t.Fatalf("%s to %s was refused: %v", transition.from, transition.to, err)
			}

			listed, err := ParseOffer(built, time.Unix(transition.at, 0))

			if err != nil {
				t.Fatalf("the republished %s listing did not parse: %v", transition.to, err)
			}

			if listed.Status != transition.to {
				t.Fatalf("status = %s, want %s", listed.Status, transition.to)
			}

			if listed.DealID != from.DealID {
				t.Fatalf("deal id moved from %q to %q", from.DealID, listed.DealID)
			}

			// The terms and the deadline are the listing's, not the republish's.
			if listed.BlakeAmount != from.BlakeAmount || listed.BTCSats != from.BTCSats {
				t.Fatalf("economics changed: %+v", listed.Offer)
			}

			if listed.ExpiresAt != from.ExpiresAt {
				t.Fatalf("expires_at moved from %d to %d", from.ExpiresAt, listed.ExpiresAt)
			}

			if listed.Age() != from.Age() {
				t.Fatalf("published_at moved from %d to %d", from.Age(), listed.Age())
			}

			if listed.CreatedAt != transition.at {
				t.Fatalf("created_at = %d, want the republish time %d",
					listed.CreatedAt, transition.at)
			}

			if offer.Nonce != from.Nonce {
				t.Fatalf("nonce changed from %q to %q", from.Nonce, offer.Nonce)
			}
		})
	}
}

// TestRepublishRefusesEdgesTheStateMachineDoesNotHave: a client that could publish any
// state from any state would make the status a claim about whatever the maker wanted
// rather than a report of what happened.
func TestRepublishRefusesEdgesTheStateMachineDoesNotHave(t *testing.T) {
	key := maker(t)
	const published = int64(1_700_000_000)

	pending := offerAt(t, key, market.StatusPending, published)
	settled := offerAt(t, key, market.StatusSuccess, published)

	refused := []struct {
		name string
		from ListedOffer
		to   market.Status
	}{
		{"pending to success", pending, market.StatusSuccess},
		{"success to pending", settled, market.StatusPending},
		{"success to in-progress", settled, market.StatusInProgress},
	}

	for _, candidate := range refused {
		if _, _, err := RepublishOffer(key, RepublishOfferOptions{
			Offer: candidate.from, Status: candidate.to, CreatedAt: published + 60,
		}); err == nil {
			t.Fatalf("%s was signed: a terminal listing came back to life", candidate.name)
		}
	}
}

// TestRepublishRefusesAnotherSigner: a different key lands in a different addressable
// slot, which is a second listing rather than a state change, so it is refused before it
// can exist.
func TestRepublishRefusesAnotherSigner(t *testing.T) {
	stranger, err := nostr.NewKey(strings.Repeat("22", 32))

	if err != nil {
		t.Fatal(err)
	}

	pending := offerAt(t, maker(t), market.StatusPending, 1_700_000_000)

	if _, _, err := RepublishOffer(stranger, RepublishOfferOptions{
		Offer: pending, Status: market.StatusCanceled, CreatedAt: 1_700_000_100,
	}); err == nil {
		t.Fatal("a stranger republished a listing it does not hold")
	}
}

// TestASwapStateIsNotAListingState: the `s` tag is a closed vocabulary. A swap state in
// it is the specific mistake worth naming, because the two words describe different
// objects and a reader that accepted one for the other would advertise a settled trade.
func TestASwapStateIsNotAListingState(t *testing.T) {
	pending := offerAt(t, maker(t), market.StatusPending, 1_700_000_000)

	built, _, err := BuildOffer(maker(t), BuildOfferOptions{
		BlakeAmount: pending.BlakeAmount,
		BTCSats:     pending.BTCSats,
		Direction:   pending.Direction,
		Status:      market.StatusPending,
		CreatedAt:   pending.CreatedAt,
		DealID:      pending.DealID,
		Nonce:       pending.Nonce,
		ExpiresAt:   pending.ExpiresAt,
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

	id, err := forged.ComputeID()

	if err != nil {
		t.Fatal(err)
	}

	forged.ID = id

	signer, err := keys.ListingKey(maker(t).Secret, pending.DealID)

	if err != nil {
		t.Fatal(err)
	}

	if err := event.Sign(&forged, signer); err != nil {
		t.Fatal(err)
	}

	if _, err := ParseOffer(forged, time.Unix(1_700_000_100, 0)); err == nil {
		t.Fatal("an offer whose status is a swap state was accepted")
	}
}

// TestDeriveStatePrefersTheStatusTag: the maker's signed status is the answer even when
// no take, match or cancellation has reached this relay.
func TestDeriveStatePrefersTheStatusTag(t *testing.T) {
	key := maker(t)
	const published = int64(1_700_000_000)

	inProgress := offerAt(t, key, market.StatusInProgress, published)

	built, _, err := RepublishOffer(key, RepublishOfferOptions{
		Offer: inProgress, Status: market.StatusSuccess, CreatedAt: published + 600,
	})

	if err != nil {
		t.Fatal(err)
	}

	derived, err := DeriveState(built, nil, published+700)

	if err != nil {
		t.Fatal(err)
	}

	if derived.State != market.StatusSuccess {
		t.Fatalf("state = %s, want success from the signed tag", derived.State)
	}
}

// TestBookAgesByPublishedAt: a republish moves created_at, and the book must not let that
// buy a listing a newer place in the list.
func TestBookAgesByPublishedAt(t *testing.T) {
	const first = int64(1_700_000_000)

	oldKey := maker(t)

	stranger, err := nostr.NewKey(strings.Repeat("22", 32))

	if err != nil {
		t.Fatal(err)
	}

	old := offerAt(t, oldKey, market.StatusPending, first)

	//
	// The old listing is republished long after a stranger listed theirs. Sorting by
	// created_at would put the old one first; sorting by published_at keeps it below the
	// stranger's, which is what "the age of the offer" means.
	//
	republished, _, err := RepublishOffer(oldKey, RepublishOfferOptions{
		Offer: old, Status: market.StatusInProgress, CreatedAt: first + 1000,
	})

	if err != nil {
		t.Fatal(err)
	}

	newerBuilt, _, err := BuildOffer(stranger, BuildOfferOptions{
		BlakeAmount: amount.Blake(2_000_000),
		BTCSats:     50_000,
		Minutes:     30,
		Direction:   market.BTCForBlake,
		CreatedAt:   first + 500,
	})

	if err != nil {
		t.Fatal(err)
	}

	entries, err := Book([]event.Event{republished, newerBuilt}, time.Unix(first+1001, 0))

	if err != nil {
		t.Fatal(err)
	}

	if len(entries) != 2 {
		t.Fatalf("%d entries, want two", len(entries))
	}

	if entries[0].EventID() != newerBuilt.ID {
		t.Fatalf("first entry is %s, want the listing published later (%s)",
			entries[0].EventID(), newerBuilt.ID)
	}
}
