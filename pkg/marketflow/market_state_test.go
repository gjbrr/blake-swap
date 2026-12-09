package marketflow

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/gjbrr/blake-swap/pkg/event"
	"github.com/gjbrr/blake-swap/pkg/keys"
)

// This file mirrors the reference's `tests/market_state_tests.py`: the ordering rules that
// decide an offer's state from competing evidence. They are the rules a marketplace cannot
// get wrong quietly — a state that depends on delivery order, or a cancellation that beats
// expiry when it happened after it, is a different market for every client that reads it.

// TestMarketStateTerminalEvidenceOutlivesExpiry: a match or cancellation that happened while
// the offer was live decides its state forever, however much time has passed.
func TestMarketStateTerminalEvidenceOutlivesExpiry(t *testing.T) {
	f := buildStateFixture(t)

	cancel, _, err := BuildCancel(maker(t), BuildCancelOptions{
		OfferID: f.offer.EventID, DealID: f.offer.DealID, CreatedAt: f.now,
	})

	if err != nil {
		t.Fatal(err)
	}

	// Read years later: the cancellation is still what happened.
	result, err := DeriveState(f.offerEvent, []event.Event{cancel}, f.offer.ExpiresAt+10_000_000)

	if err != nil {
		t.Fatal(err)
	}

	if result.State != StateCanceled {
		t.Fatalf("state = %s, want CANCELLED long after expiry", result.State)
	}
}

// TestMarketStateCancellationAtExpiryCannotOverrideExpiry: a cancellation created at the
// expiry instant is not evidence about a live offer.
func TestMarketStateCancellationAtExpiryCannotOverrideExpiry(t *testing.T) {
	f := buildStateFixture(t)

	atExpiry, _, err := BuildCancel(maker(t), BuildCancelOptions{
		OfferID: f.offer.EventID, DealID: f.offer.DealID, CreatedAt: f.offer.ExpiresAt,
	})

	if err != nil {
		t.Fatal(err)
	}

	result, err := DeriveState(f.offerEvent, []event.Event{atExpiry}, f.offer.ExpiresAt)

	if err != nil {
		t.Fatal(err)
	}

	if result.State != StateExpired {
		t.Fatalf("state = %s, want EXPIRED: a cancellation at expiry is not evidence", result.State)
	}
}

// TestMarketStateTieBreakIsDeterministic: two terminal events that share a timestamp are
// ordered by event id, so every reader derives the same state.
func TestMarketStateTieBreakIsDeterministic(t *testing.T) {
	f := buildStateFixture(t)

	cancel, _, err := BuildCancel(maker(t), BuildCancelOptions{
		OfferID: f.offer.EventID, DealID: f.offer.DealID, CreatedAt: f.now,
	})

	if err != nil {
		t.Fatal(err)
	}

	match, _, err := BuildMatch(maker(t), BuildMatchOptions{
		Expiration:  4000000000,
		Offer:       f.offer,
		OfferEvent:  f.offerEvent,
		TakeEvent:   f.takeEvent,
		Taker:       &f.take,
		SwapID:      "aaaa00000001",
		BlakeAmount: f.offer.BlakeAmount,
		BTCSats:     f.offer.BTCSats,
		CreatedAt:   f.now,
	})

	if err != nil {
		t.Fatal(err)
	}

	// One of the two ids is lower; that one wins, whatever order they arrive in.
	want := StateCanceled

	if match.ID < cancel.ID {
		want = StateInProgress
	}

	for _, evidence := range [][]event.Event{
		{cancel, match, f.takeEvent},
		{match, cancel, f.takeEvent},
	} {
		result, err := DeriveState(f.offerEvent, evidence, f.now)

		if err != nil {
			t.Fatal(err)
		}

		if result.State != want {
			t.Fatalf("state = %s, want %s (the lower id wins a tie)", result.State, want)
		}
	}
}

// TestMarketStateWithoutEvidenceUsesTheClock: an offer with no terminal evidence is open
// until its expiry, and expired from that instant on.
func TestMarketStateWithoutEvidenceUsesTheClock(t *testing.T) {
	f := buildStateFixture(t)

	result, err := DeriveState(f.offerEvent, nil, f.offer.ExpiresAt-1)

	if err != nil {
		t.Fatal(err)
	}

	if result.State != StatePending {
		t.Fatalf("state = %s, want OPEN before expiry", result.State)
	}

	result, err = DeriveState(f.offerEvent, nil, f.offer.ExpiresAt)

	if err != nil {
		t.Fatal(err)
	}

	if result.State != StateExpired {
		t.Fatalf("state = %s, want EXPIRED at expiry", result.State)
	}
}

// TestCancellationAppliesAVersionTwoCancel: the state derivation validated a
// cancellation itself and accepted only version 1, while ParseCancel accepted 1
// and 2. A version-2 cancellation therefore verified, parsed, and was then
// ignored when the state was derived. One validator now, so both readers agree.
func TestCancellationAppliesAVersionTwoCancel(t *testing.T) {
	f := buildStateFixture(t)
	mk := maker(t)

	cancel, _, err := BuildCancel(mk, BuildCancelOptions{
		OfferID: f.offer.EventID, DealID: f.offer.DealID, CreatedAt: f.now,
	})

	if err != nil {
		t.Fatal(err)
	}

	var content map[string]any

	if err := json.Unmarshal([]byte(cancel.Content), &content); err != nil {
		t.Fatal(err)
	}

	content["version"] = 2

	canonical, err := event.CanonicalJSON(content)

	if err != nil {
		t.Fatal(err)
	}

	listing, err := keys.ListingKey(mk.Secret, f.offer.DealID)

	if err != nil {
		t.Fatal(err)
	}

	second, err := signWith(
		cancel.Pubkey, listing, canonical, cancel.Tags, cancel.CreatedAt, cancel.Kind, 0,
	)

	if err != nil {
		t.Fatal(err)
	}

	if !CancellationApplies(second, f.offer.EventID, f.offer.Maker, f.offer.DealID, time.Unix(f.now, 0)) {
		t.Fatal("a version-2 cancellation was ignored by the state derivation")
	}
}
