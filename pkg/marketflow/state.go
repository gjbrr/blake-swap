package marketflow

import (
	"encoding/json"
	"sort"
	"time"

	"github.com/gjbrr/blake-swap/pkg/event"
	"github.com/gjbrr/blake-swap/pkg/market"
)

// OfferState is what a marketplace can say about one advertisement.
//
// The values are NIP-69's, and they are the same strings a maker signs in the `s` tag.
// Two vocabularies for one fact would need a mapping table, and a mapping table is a
// place for the two to disagree: a reader that showed "OPEN" for an offer the maker had
// marked `in-progress` would advertise a trade that was already being taken.
type OfferState = market.Status

// The five states. success, canceled and expired are terminal; pending and in-progress
// are the states of a listing that is still moving.
const (
	StatePending    = market.StatusPending
	StateInProgress = market.StatusInProgress
	StateSuccess    = market.StatusSuccess
	StateCanceled   = market.StatusCanceled
	StateExpired    = market.StatusExpired
)

// StateResult is the derived state of one offer.
type StateResult struct {
	State    OfferState
	Offer    ListedOffer
	CancelID string
	MatchID  string
}

// CancellationApplies reports whether an event cancels this exact offer.
//
// It answers *false* rather than erroring for an event that is not a cancel: a
// marketplace is a stream of events from many offers, and "this one is not about
// that offer" is the normal case, not a failure. Authenticity is still required —
// an unverifiable event is not evidence of anything.
func CancellationApplies(e event.Event, offerID, maker, dealID string, now time.Time) bool {
	if err := event.Verify(e, now); err != nil {
		return false
	}

	slot, err := marketEventSlot(e, event.KindMarketCancel, CancelTag)

	if err != nil {
		return false
	}

	//
	// A v2 cancellation names the deal's slot. When both sides know the slot and
	// disagree, the cancellation is about a different advertisement: an `e` tag is
	// not enough on its own if the event claims a different deal.
	//
	if slotConflicts(slot, dealID) {
		return false
	}

	var message map[string]any

	if err := json.Unmarshal([]byte(e.Content), &message); err != nil {
		return false
	}

	if message["type"] != "market-cancel" {
		return false
	}

	if version, ok := message["version"]; !ok || toInt(version) != 1 {
		return false
	}

	if createdAt, ok := message["created_at"]; !ok || toInt(createdAt) != e.CreatedAt {
		return false
	}

	if message["offer_id"] != offerID {
		return false
	}

	if !e.HasTag("e", offerID) {
		return false
	}

	//
	// Only the signer of the original offer may cancel it. A cancellation signed by
	// anyone else is a valid event about nothing.
	//
	return e.Pubkey == maker
}

// terminal is one candidate terminal event.
type terminal struct {
	createdAt int64
	kind      uint16
	id        string
	state     OfferState
	matchID   string
	cancelID  string
}

// DeriveState reports what is true about one offer, given the market events seen.
//
// The maker's own status is the answer whenever it is anything but pending. The `s`
// tag is signed, the addressable slot holds the newest signed fact, and a maker that
// has said success or canceled is reporting what happened to their own listing: no
// other event can be better evidence than that. Reading a take instead would make the
// answer depend on whether the taker's event reached this relay, which is exactly the
// inference the status tag removes.
//
// Evidence is the fallback, and it can only move a pending listing: a match or a
// cancellation that happened while the offer was live makes it in-progress or canceled
// however much wall-clock time has passed since, because the marketplace's history is
// not rewritten by expiry. A maker-signed but economically inconsistent match is not
// evidence of anything, so it cannot hide a live offer.
func DeriveState(
	offerEvent event.Event, marketEvents []event.Event, now int64,
) (*StateResult, error) {
	if now == 0 {
		now = time.Now().Unix()
	}

	asOf := time.Unix(now, 0)

	offer, err := ParseOffer(offerEvent, asOf)

	if err != nil {
		return nil, err
	}

	if offer.Status != market.StatusPending {
		return &StateResult{State: offer.Status, Offer: *offer}, nil
	}

	byID := map[string]event.Event{}

	for _, e := range marketEvents {
		if e.ID != "" {
			byID[e.ID] = e
		}
	}

	var terminalEvents []terminal

	for _, e := range marketEvents {
		if e.CreatedAt >= offer.ExpiresAt {
			continue
		}

		if CancellationApplies(e, offer.EventID, offer.Maker, offer.DealID, asOf) {
			terminalEvents = append(terminalEvents, terminal{
				createdAt: e.CreatedAt,
				kind:      e.Kind,
				id:        e.ID,
				state:     StateCanceled,
				cancelID:  e.ID,
			})

			continue
		}

		var message map[string]any

		if err := json.Unmarshal([]byte(e.Content), &message); err != nil {
			continue
		}

		if message["type"] != "market-match" {
			continue
		}

		takeID, _ := message["take_id"].(string)

		takeEvent, ok := byID[takeID]

		if !ok {
			continue
		}

		if _, err := ParseMatch(e, offerEvent, takeEvent, asOf); err != nil {
			continue
		}

		terminalEvents = append(terminalEvents, terminal{
			createdAt: e.CreatedAt,
			kind:      e.Kind,
			id:        e.ID,
			state:     StateInProgress,
			matchID:   e.ID,
		})
	}

	if len(terminalEvents) > 0 {
		//
		// The first valid terminal event wins, and the event id breaks a tie between
		// two that share a timestamp — otherwise the answer would depend on the order
		// a relay happened to deliver them in.
		//
		sort.Slice(terminalEvents, func(i, j int) bool {
			if terminalEvents[i].createdAt != terminalEvents[j].createdAt {
				return terminalEvents[i].createdAt < terminalEvents[j].createdAt
			}

			// During the migration the same fact arrives in both shapes. The
			// addressable event is authoritative, so it wins the tie whatever the
			// two event ids happen to sort like. Between two addressable kinds the
			// ids decide, as they always did: the order has to be total.
			leftLegacy := terminalEvents[i].kind == event.KindTextNote
			rightLegacy := terminalEvents[j].kind == event.KindTextNote

			if leftLegacy != rightLegacy {
				return !leftLegacy
			}

			return terminalEvents[i].id < terminalEvents[j].id
		})

		first := terminalEvents[0]

		return &StateResult{
			State:    first.state,
			Offer:    *offer,
			CancelID: first.cancelID,
			MatchID:  first.matchID,
		}, nil
	}

	state := StatePending

	if offer.ExpiresAt <= now {
		state = StateExpired
	}

	return &StateResult{State: state, Offer: *offer}, nil
}

// toInt converts a decoded JSON number to an integer, or -1 when it is not one.
func toInt(value any) int64 {
	switch typed := value.(type) {
	case int:
		return int64(typed)
	case int64:
		return typed
	case float64:
		if typed != float64(int64(typed)) {
			return -1
		}

		return int64(typed)
	}

	return -1
}
