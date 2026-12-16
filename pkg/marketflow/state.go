package marketflow

import (
	"encoding/json"
	"math"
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
	slot, err := marketEventSlot(e, event.KindMarketCancel, CancelTag)

	if err != nil {
		return false
	}

	if slotConflicts(slot, dealID) {
		return false
	}

	//
	// One validator, the same one every other reader of a cancellation uses. The
	// hand-written version here accepted only version 1 and skipped the platform
	// and tag checks, so a cancellation could verify and parse everywhere and be
	// ignored when the state was derived.
	//
	cancel, err := ParseCancel(e, now)

	if err != nil {
		return false
	}

	if cancel.OfferID != offerID {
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
	return DeriveStateIndexed(offerEvent, marketEvents, NewMarketIndex(marketEvents), now)
}

// MarketIndex is one scan's prepared view of the market events.
//
// It holds the events by id and the matches and cancellations grouped by the offer
// they name, so a book scan parses each content once instead of once per offer. A
// marketplace is a stream from strangers: without the grouping, every listing paid
// for a JSON parse of every event in the set.
type MarketIndex struct {
	byID    map[string]event.Event
	matches map[string][]event.Event
	cancels map[string][]event.Event
}

// NewMarketIndex prepares the index for a scan over these events.
func NewMarketIndex(events []event.Event) *MarketIndex {
	index := &MarketIndex{
		byID:    make(map[string]event.Event, len(events)),
		matches: make(map[string][]event.Event),
		cancels: make(map[string][]event.Event),
	}

	for _, e := range events {
		if e.ID == "" {
			continue
		}

		index.byID[e.ID] = e

		var message map[string]any

		if err := json.Unmarshal([]byte(e.Content), &message); err != nil {
			continue
		}

		offerID, _ := message["offer_id"].(string)

		if offerID == "" {
			continue
		}

		switch message["type"] {
		case "market-match":
			index.matches[offerID] = append(index.matches[offerID], e)
		case "market-cancel":
			index.cancels[offerID] = append(index.cancels[offerID], e)
		}
	}

	return index
}

// DeriveStateIndexed is DeriveState over an index built once for a whole scan.
func DeriveStateIndexed(
	offerEvent event.Event, marketEvents []event.Event, index *MarketIndex, now int64,
) (*StateResult, error) {
	if index == nil {
		index = NewMarketIndex(marketEvents)
	}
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

	byID := index.byID

	var terminalEvents []terminal

	consider := func(e event.Event) (bool, error) {
		if e.CreatedAt >= offer.ExpiresAt {
			return false, nil
		}

		if CancellationApplies(e, offer.EventID, offer.Maker, offer.DealID, asOf) {
			terminalEvents = append(terminalEvents, terminal{
				createdAt: e.CreatedAt,
				kind:      e.Kind,
				id:        e.ID,
				state:     StateCanceled,
				cancelID:  e.ID,
			})

			return true, nil
		}

		var message map[string]any

		if err := json.Unmarshal([]byte(e.Content), &message); err != nil {
			return false, nil
		}

		if message["type"] != "market-match" {
			return false, nil
		}

		takeID, _ := message["take_id"].(string)

		takeEvent, ok := byID[takeID]

		if !ok {
			//
			// The take is not required for the narrower statement a maker signs about
			// its own offer. The match restates the offer's economics, names the offer,
			// and is signed by the listing key, so it is still evidence that the deal
			// started when the take's event is missing from this relay or this cache.
			// Dropping it here would make a matched listing look pending and takeable,
			// and a second taker would be accepted against a deal that already exists.
			//
			parsed, err := parseMatchOfferClaims(e, offerEvent, offer, asOf)

			if err != nil || len(parsed.TakeID) != 64 {
				return false, nil
			}

			terminalEvents = append(terminalEvents, terminal{
				createdAt: e.CreatedAt,
				kind:      e.Kind,
				id:        e.ID,
				state:     StateInProgress,
				matchID:   e.ID,
			})

			return true, nil
		}

		if _, err := ParseMatch(e, offerEvent, takeEvent, asOf); err != nil {
			return false, nil
		}

		terminalEvents = append(terminalEvents, terminal{
			createdAt: e.CreatedAt,
			kind:      e.Kind,
			id:        e.ID,
			state:     StateInProgress,
			matchID:   e.ID,
		})

		return true, nil
	}

	//
	// Only this offer's cancellations and matches can change its state, and the index
	// has already grouped them. The order within each group is the input order, and the
	// terminal sort below decides anyway.
	//
	for _, e := range index.cancels[offer.EventID] {
		if _, err := consider(e); err != nil {
			return nil, err
		}
	}

	for _, e := range index.matches[offer.EventID] {
		if _, err := consider(e); err != nil {
			return nil, err
		}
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
		// An integral float can still be outside int64, and that conversion is
		// implementation-defined: refuse it rather than compare garbage.
		if typed > math.MaxInt64 || typed < math.MinInt64 ||
			typed != float64(int64(typed)) {
			return -1
		}

		return int64(typed)
	}

	return -1
}
