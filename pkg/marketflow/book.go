package marketflow

import (
	"encoding/json"
	"sort"
	"time"

	"github.com/gjbrr/blake-swap/pkg/event"
	"github.com/gjbrr/blake-swap/pkg/market"
	"github.com/gjbrr/blake-swap/pkg/nostr"
)

// Entry is one advertisement with the state the evidence supports.
//
// The point of an entry is that a client never derives state itself: pending,
// in-progress, success, canceled and expired are decided here, from authenticated
// events, and a UI renders what it is told. Two clients that each re-derived the rules
// would eventually disagree about whether an offer was still takeable.
type Entry struct {
	// Offer is the parsed, authenticated advertisement.
	Offer ListedOffer
	// State is what the evidence makes true.
	State OfferState
	// CancelID and MatchID name the event that settled the offer, when one did.
	CancelID string
	MatchID  string
}

// EventID is the offer event's id.
func (e Entry) EventID() string { return e.Offer.EventID }

// Takeable reports whether the offer can still be taken.
func (e Entry) Takeable() bool { return e.State.Takeable() }

// Book derives canonical state for every valid offer in a set of market events.
//
// events may be any mixture of offers, takes, matches and cancellations, from any
// number of relays and from local storage, in any order: duplicates are dropped by
// event id, and an event that does not verify is not evidence of anything. That is
// why the caller can simply concatenate a relay's recent read with the local cache —
// a relay read is a discovery window, not the protocol's history, and the cache is
// what makes a cancellation seen yesterday still count today.
//
// Invalid offers are skipped rather than failing the scan: a marketplace is a stream
// from strangers, and one malformed advertisement must not blind a client to the rest.
func Book(events []event.Event, now time.Time) []Entry {
	if now.IsZero() {
		now = time.Now()
	}

	verified := make([]event.Event, 0, len(events))
	seen := make(map[string]bool, len(events))

	for _, e := range events {
		if e.ID == "" || seen[e.ID] {
			continue
		}

		if err := event.Verify(e, now); err != nil {
			continue
		}

		seen[e.ID] = true
		verified = append(verified, e)
	}

	//
	// Only a canonical, protocol-valid offer becomes a candidate, and one slot
	// holds one candidate: during the migration a listing arrives in both shapes,
	// and an addressable slot is supposed to hold the newest fact, not two copies
	// of it.
	//
	type candidate struct {
		event event.Event
		offer *ListedOffer
	}

	slots := make(map[string]candidate, len(verified))
	order := make([]string, 0, len(verified))

	for _, e := range verified {
		listed, err := ParseOffer(e, now)

		if err != nil {
			continue
		}

		key := offerSlot(e, listed)

		current, present := slots[key]

		if !present {
			slots[key] = candidate{event: e, offer: listed}
			order = append(order, key)

			continue
		}

		if supersedes(e, current.event) {
			slots[key] = candidate{event: e, offer: listed}
		}
	}

	entries := make([]Entry, 0, len(order))

	// One index for the whole scan: grouping each match and cancellation under the
	// offer it names is what keeps a book read from parsing every event once per
	// listing.
	index := NewMarketIndex(verified)

	for _, key := range order {
		winner := slots[key]

		derived, err := DeriveStateIndexed(winner.event, verified, index, now.Unix())

		if err != nil {
			continue
		}

		entries = append(entries, Entry{
			Offer:    derived.Offer,
			State:    derived.State,
			CancelID: derived.CancelID,
			MatchID:  derived.MatchID,
		})
	}

	// Newest first by the moment the listing was first published, and by id within the
	// same second, so two clients listing the same evidence produce the same order. The
	// sort is by published_at, not created_at: every republish moves created_at, and
	// sorting by it would let a maker bump an old offer to the top by reporting on it.
	sort.SliceStable(entries, func(i, j int) bool {
		left, right := entries[i].Offer, entries[j].Offer

		if left.Age() != right.Age() {
			return left.Age() > right.Age()
		}

		return left.EventID > right.EventID
	})

	return entries
}

// offerSlot is the addressable slot one listing occupies.
//
// A v2 listing names it in `d`. A pre-v2 listing had no slot, so its event id is
// the closest thing to an identity it has.
func offerSlot(e event.Event, listed *ListedOffer) string {
	if listed.DealID != "" {
		return e.Pubkey + "|" + listed.DealID
	}

	return e.Pubkey + "|e:" + e.ID
}

// supersedes reports whether a replaces b for the same slot.
//
// The addressable kind wins over the legacy kind, because during the migration the
// two events are the same fact and the v2 one is authoritative. Within one shape,
// the newer event wins, and the event id breaks a tie so that two clients that saw
// the same events choose the same winner.
func supersedes(a, b event.Event) bool {
	if (a.Kind == event.KindTextNote) != (b.Kind == event.KindTextNote) {
		return a.Kind != event.KindTextNote
	}

	if a.CreatedAt != b.CreatedAt {
		return a.CreatedAt > b.CreatedAt
	}

	return a.ID > b.ID
}

// OpenOffers returns the entries that can be taken now, in book order.
//
// This is the older, human-facing view of the market: expired offers and valid
// cancellations are hidden, because somebody looking for a trade is not helped by
// either. An offer whose maker has accepted a take is hidden by the same rule: it is
// no longer advertised, whatever the taker's event says.
func OpenOffers(entries []Entry) []Entry {
	open := make([]Entry, 0, len(entries))

	for _, entry := range entries {
		if entry.Takeable() {
			open = append(open, entry)
		}
	}

	return open
}

// MarketFilters are the subscriptions one canonical market read issues.
//
// Cancellations, matches and takes are asked for in larger numbers than offers, and that
// is not a tuning choice: they are the evidence that settles offers, so a window sized
// for advertisements would routinely hide the events that make one in-progress or
// canceled. The take matters even when the match is present, because the full check of
// a match binds it to the take it names; reading only the match would leave that check
// with nothing to compare. The reference sizes them the same way.
func MarketFilters(limit int) []nostr.Filter {
	if limit <= 0 {
		limit = 50
	}

	evidence := limit * 4

	if evidence < 100 {
		evidence = 100
	}

	filters := []nostr.Filter{
		{Kinds: []int{int(event.KindMarketOffer)}, Limit: limit},
		{Kinds: []int{int(event.KindMarketCancel)}, Limit: evidence},
		{Kinds: []int{int(event.KindMarketMatch)}, Limit: evidence},
		{Kinds: []int{int(event.KindMarketTake)}, Limit: evidence},
	}

	if event.DualRead {
		filters = append(filters,
			nostr.Filter{Kinds: []int{int(event.KindTextNote)}, Topics: []string{MarketTag}, Limit: limit},
			nostr.Filter{Kinds: []int{int(event.KindTextNote)}, Topics: []string{CancelTag}, Limit: evidence},
			nostr.Filter{Kinds: []int{int(event.KindTextNote)}, Topics: []string{MatchTag}, Limit: evidence},
			nostr.Filter{Kinds: []int{int(event.KindTextNote)}, Topics: []string{TakeTag}, Limit: evidence},
		)
	}

	return filters
}

// TakeEntry is one valid take of an offer.
type TakeEntry struct {
	// Event is the signed take.
	Event event.Event
	// Take is its parsed terms.
	Take market.Take
	// EventID and Taker are the event's id and author.
	EventID string
	Taker   string
}

// TakesFor returns the valid takes of one offer, newest first.
//
// A take is valid when it proves itself and when it is *about this offer*: the same
// economics, the same direction, the roles the direction implies, and an author who is
// the taker it names. Every one of those is a way to ask for a different trade than the
// offer describes, so a take that fails any of them is not a worse take, it is not a
// take at all.
func TakesFor(offer *ListedOffer, evidence []event.Event, now time.Time) []TakeEntry {
	if offer == nil {
		return nil
	}

	if now.IsZero() {
		now = time.Now()
	}

	seen := map[string]bool{}
	entries := make([]TakeEntry, 0, len(evidence))

	byTake := map[string]TakeEntry{}
	takeOrder := make([]string, 0, len(evidence))

	for _, e := range evidence {
		if e.ID == "" || seen[e.ID] {
			continue
		}
		seen[e.ID] = true

		if !event.MessageKind(e, event.TypeMarketTake) {
			continue
		}

		if referenced, ok := e.TagValue("e"); !ok || referenced != offer.EventID {
			continue
		}

		take, err := ParseTake(e, now)

		if err != nil {
			continue
		}

		if err := take.ValidateAgainstOffer(offer.Offer, offer.EventID, offer.Maker); err != nil {
			continue
		}

		if slot, ok := e.TagValue("d"); ok && slotConflicts(slot, offer.DealID) {
			continue
		}

		//
		// During the migration the same take arrives twice. The nonce is the
		// taker's own unique value for one take, so it identifies the fact across
		// both shapes; the addressable event wins when both are present.
		//
		key := e.Pubkey + "|" + take.Nonce

		if take.Nonce == "" {
			key = "id|" + e.ID
		}

		entry := TakeEntry{Event: e, Take: *take, EventID: e.ID, Taker: e.Pubkey}

		current, present := byTake[key]

		if !present {
			byTake[key] = entry
			takeOrder = append(takeOrder, key)

			continue
		}

		if supersedes(e, current.Event) {
			byTake[key] = entry
		}
	}

	for _, key := range takeOrder {
		entries = append(entries, byTake[key])
	}

	// Newest first, which is the order the reference lists them in: the take a maker
	// is deciding about is usually the most recent one.
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].Event.CreatedAt != entries[j].Event.CreatedAt {
			return entries[i].Event.CreatedAt > entries[j].Event.CreatedAt
		}

		return entries[i].Event.ID > entries[j].Event.ID
	})

	return entries
}

// MatchEntry is one verified match, with the events it binds.
type MatchEntry struct {
	// Event is the signed match.
	Event event.Event
	// Match is its verified content, cross-checked against both referenced events.
	Match ParsedMatch
	// Offer and Take are the events it names.
	Offer event.Event
	Take  event.Event
}

// MatchesFor returns the verified matches that name this participant, newest first.
//
// A match introduces no new claims: everything in it can be re-derived from the offer
// and tak it names, and ParseMatch re-derives all of it. So a match is only evidence
// when *both* referenced events are present and valid, which is why this resolves them
// from the evidence set and drops a match that cannot be resolved rather than reporting
// it unverified.
//
// Nothing is fetched here. The caller decides where evidence comes from, so a relay read
// and a cache merge are the same call.
func MatchesFor(participant string, evidence []event.Event, now time.Time) []MatchEntry {
	if participant == "" {
		return nil
	}

	if now.IsZero() {
		now = time.Now()
	}

	byID := make(map[string]event.Event, len(evidence))

	for _, e := range evidence {
		if e.ID != "" {
			byID[e.ID] = e
		}
	}

	seen := map[string]bool{}
	byMatch := map[string]MatchEntry{}
	matchOrder := make([]string, 0, len(evidence))
	entries := make([]MatchEntry, 0, len(evidence))

	for _, candidate := range evidence {
		if candidate.ID == "" || seen[candidate.ID] {
			continue
		}

		if !event.MessageKind(candidate, event.TypeMarketMatch) {
			continue
		}

		var message map[string]any

		if err := json.Unmarshal([]byte(candidate.Content), &message); err != nil {
			continue
		}

		offerID, _ := message["offer_id"].(string)
		takeID, _ := message["take_id"].(string)

		offerEvent, ok := byID[offerID]

		if !ok {
			continue
		}

		takeEvent, ok := byID[takeID]

		if !ok {
			continue
		}

		parsed, err := ParseMatch(candidate, offerEvent, takeEvent, now)

		if err != nil {
			continue
		}

		//
		// The party is the identity, not the listing key that signed the match: a taker's
		// inbox is a list of trades with people, and the listing key is not a person.
		//
		if parsed.MakerIdentity != participant && parsed.Taker != participant {
			continue
		}

		key := "id|" + candidate.ID

		if parsed.SwapID != "" {
			key = parsed.Maker + "|" + parsed.SwapID + "|" + parsed.OfferID + "|" + parsed.TakeID
		}

		entry := MatchEntry{Event: candidate, Match: *parsed, Offer: offerEvent, Take: takeEvent}

		current, present := byMatch[key]

		if !present {
			byMatch[key] = entry
			matchOrder = append(matchOrder, key)

			continue
		}

		if supersedes(candidate, current.Event) {
			byMatch[key] = entry
		}
	}

	for _, key := range matchOrder {
		entries = append(entries, byMatch[key])
	}

	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].Event.CreatedAt != entries[j].Event.CreatedAt {
			return entries[i].Event.CreatedAt > entries[j].Event.CreatedAt
		}

		return entries[i].Event.ID > entries[j].Event.ID
	})

	return entries
}
