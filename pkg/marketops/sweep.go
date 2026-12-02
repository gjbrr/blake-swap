package marketops

import (
	"context"
	"fmt"

	"github.com/gjbrr/blake-swap/pkg/event"
	"github.com/gjbrr/blake-swap/pkg/market"
	"github.com/gjbrr/blake-swap/pkg/marketflow"
	"github.com/gjbrr/blake-swap/pkg/state"
)

// ListingStatus is one listing a sweep moved, or failed to move.
type ListingStatus struct {
	// OfferID is the listing that was republished.
	OfferID string
	// DealID is its addressable slot, which is also the swap id of the deal it became.
	DealID string
	// From and To are the states it moved between.
	From, To market.Status
	// Published is the republished event, empty when the republish failed.
	Published event.Event
	// RelaysAccepted is how many relays took the republish.
	RelaysAccepted int
	// Err is why the republish failed. A sweep reports every failure and keeps going:
	// one listing a relay refuses must not leave the rest of the maker's list stale.
	Err string
}

// PublishListingStatus republishes one listing in a new state.
//
// It refuses anything the state machine does not allow, so the transitions live in one
// place: a caller cannot publish success for a pending listing, or take a canceled one
// back to in-progress.
func PublishListingStatus(
	ctx context.Context, env *Env, listed marketflow.ListedOffer, status market.Status,
) (event.Event, int, error) {
	if env.Client == nil || env.Identity == nil {
		return event.Event{}, 0, fmt.Errorf("a listing status needs a relay client and an identity")
	}

	built, _, err := marketflow.RepublishOffer(env.Identity, marketflow.RepublishOfferOptions{
		Offer:     listed,
		Status:    status,
		CreatedAt: env.now().Unix(),
	})

	if err != nil {
		return event.Event{}, 0, err
	}

	// The listing is signed by its own key, so the twin the migration's dual write publishes
	// has to be signed by that key too.
	signing, err := marketflow.SigningKey(env.Identity, listed.DealID)

	if err != nil {
		return event.Event{}, 0, err
	}

	report, err := env.Client.PublishPair(ctx, built, signing)

	if err != nil {
		return event.Event{}, 0, err
	}

	// Cached before the caller can act on it: a republished listing this machine signed
	// has to stay readable from its own cache after the relay window closes.
	if env.Client.Cache != nil {
		_ = env.Client.Cache.Put(ctx, built)
	}

	return built, report.Accepted, nil
}

// dealOutcome is what this participant's durable record says about one deal.
func (e *Env) dealOutcome(ctx context.Context, dealID string) marketflow.DealOutcome {
	if e.Records == nil || dealID == "" {
		return marketflow.DealLive
	}

	record, err := e.Records.Load(ctx, dealID)

	if err != nil || record == nil {
		return marketflow.DealLive
	}

	switch record.State {
	case state.Complete:
		return marketflow.DealSettled
	case state.BTCRefunded, state.BlakeRefunded:
		return marketflow.DealFailed
	}

	return marketflow.DealLive
}

// SweepListings republishes this participant's stale listings in the state its own
// evidence now supports.
//
// It is the counterpart of the accept and cancel paths, which report their transition as
// they make it. Completion and expiry have no such moment: a swap finishes in a claim or
// a refund command, and a listing runs out when nothing happens at all, so both are
// noticed later, by the maker's client, from evidence it already holds.
//
// The entries are the book the caller has already derived. Only this identity's listings
// are republished, and only when the state machine allows the move.
func SweepListings(ctx context.Context, env *Env, entries []marketflow.Entry) ([]ListingStatus, error) {
	if env.Client == nil || env.Identity == nil {
		return nil, fmt.Errorf("a listing sweep needs a relay client and an identity")
	}

	out := make([]ListingStatus, 0, len(entries))

	for _, entry := range entries {
		if !entry.Offer.OwnedBy(env.Identity) || entry.Offer.DealID == "" {
			continue
		}

		next, changed := marketflow.NextStatus(
			entry.Offer.Status, entry.State, env.dealOutcome(ctx, entry.Offer.DealID),
		)

		if !changed {
			continue
		}

		status := ListingStatus{
			OfferID: entry.EventID(),
			DealID:  entry.Offer.DealID,
			From:    entry.Offer.Status,
			To:      next,
		}

		built, accepted, err := PublishListingStatus(ctx, env, entry.Offer, next)

		if err != nil {
			status.Err = err.Error()
		} else {
			status.Published = built
			status.RelaysAccepted = accepted
		}

		out = append(out, status)
	}

	return out, nil
}

// SweepSummary renders what a sweep did in one line, for a screen or a terminal.
func SweepSummary(statuses []ListingStatus) string {
	if len(statuses) == 0 {
		return ""
	}

	moved, failed := 0, 0

	for _, status := range statuses {
		if status.Err != "" {
			failed++

			continue
		}

		moved++
	}

	return fmt.Sprintf("listing status: %d republished, %d refused", moved, failed)
}
