package marketflow

import (
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/gjbrr/blake-swap/pkg/amount"
	"github.com/gjbrr/blake-swap/pkg/event"
	"github.com/gjbrr/blake-swap/pkg/keys"
	"github.com/gjbrr/blake-swap/pkg/market"
	"github.com/gjbrr/blake-swap/pkg/nostr"
)

// MatchTag identifies a market match.
const MatchTag = "blake-swap-market-match"

// BuildMatchOptions is what a maker decides when sealing a trade.
type BuildMatchOptions struct {
	// Offer is the parsed offer being matched.
	Offer ListedOffer
	// OfferEvent and TakeEvent are the exact signed events the match references.
	OfferEvent, TakeEvent event.Event
	// Taker is the take's parsed content.
	Taker *market.Take
	// SwapID is the atomic swap the match binds.
	SwapID string
	// BlakeAmount and BTCSats are the agreed terms.
	BlakeAmount amount.Blake
	BTCSats     int64
	// Expiration is the deal's last timeout, from the swap record: the match
	// describes a live deal and stops mattering when the deal does. Zero is
	// refused.
	Expiration int64
	// CreatedAt pins the event time. Zero means now.
	CreatedAt int64
}

// BuildMatch builds and signs a market match.
//
// A match is the maker's receipt that a particular take was accepted for a
// particular swap. It embeds no new terms: it restates the offer's economics and
// names the take, so any reader can re-derive every claim from the two events it
// references.
func BuildMatch(key *nostr.Key, opts BuildMatchOptions) (event.Event, market.Match, error) {
	if key == nil {
		return event.Event{}, market.Match{}, fmt.Errorf("a market match needs an identity")
	}

	//
	// Only the original maker may seal the trade. A taker that could publish a
	// match would be able to choose which take it is matched with. The check is on the
	// listing rather than on the key, because the listing is signed by a key derived for it
	// and the identity that holds it is what the match is about to reveal.
	//
	if !opts.Offer.OwnedBy(key) {
		return event.Event{}, market.Match{}, fmt.Errorf(
			"SECURITY FAILURE: market match must be signed by the offer's maker",
		)
	}

	//
	// A listing the identity signed directly has no deal id and no listing key,
	// so there is no key a match could be sealed with. Refusing it here keeps the
	// failure at the one point that has not created a swap yet.
	//
	if !opts.Offer.SealableBy(key) {
		return event.Event{}, market.Match{}, fmt.Errorf(
			"a match cannot be sealed for this listing: it is signed by the identity, not by a listing key",
		)
	}

	if opts.Taker == nil {
		return event.Event{}, market.Match{}, fmt.Errorf("a market match needs the take it seals")
	}

	if opts.Taker.OfferID != opts.Offer.EventID {
		return event.Event{}, market.Match{}, fmt.Errorf(
			"the take does not reference the offer",
		)
	}

	if opts.Taker.Taker != opts.TakeEvent.Pubkey {
		return event.Event{}, market.Match{}, fmt.Errorf(
			"the take is not signed by its taker",
		)
	}

	if len(opts.SwapID) != 12 {
		return event.Event{}, market.Match{}, fmt.Errorf("atomic swap ID must be 12 hex characters")
	}

	createdAt := opts.CreatedAt

	if createdAt == 0 {
		createdAt = time.Now().Unix()
	}

	if createdAt < opts.TakeEvent.CreatedAt {
		return event.Event{}, market.Match{}, fmt.Errorf(
			"market match predates the take",
		)
	}

	if createdAt >= opts.Offer.ExpiresAt {
		return event.Event{}, market.Match{}, fmt.Errorf(
			"market match was created at or after offer expiry",
		)
	}

	match := market.Match{
		Version:       opts.Offer.Version,
		OfferID:       opts.Offer.EventID,
		TakeID:        opts.TakeEvent.ID,
		SwapID:        opts.SwapID,
		Maker:         opts.Offer.Maker,
		MakerIdentity: key.Public,
		Taker:         opts.Taker.Taker,
		BlakeAmount:   opts.BlakeAmount,
		BTCSats:       opts.BTCSats,
		CreatedAt:     createdAt,
	}

	message := map[string]any{
		"type":           "market-match",
		"version":        opts.Offer.Version,
		"offer_id":       opts.Offer.EventID,
		"take_id":        opts.TakeEvent.ID,
		"swap_id":        opts.SwapID,
		"maker":          opts.Offer.Maker,
		"maker_identity": key.Public,
		"taker":          opts.Taker.Taker,
		"base":           "BLAKE",
		"quote":          "BTC",
		"blake_amount":   countString(opts.BlakeAmount),
		"btc_sats":       opts.BTCSats,
		"created_at":     createdAt,
	}

	if opts.Expiration <= 0 {
		return event.Event{}, market.Match{}, fmt.Errorf(
			"a market match needs the deal's expiration",
		)
	}

	tags := [][]string{
		{"d", opts.SwapID},
		{"e", opts.Offer.EventID},
		{"e", opts.TakeEvent.ID},
		{"p", opts.Taker.Taker},
		// The maker's identity is addressed as well, so the maker can find the matches it
		// published with one subscription. The event author is a listing key, which no
		// filter can name, and this tag reveals nothing the match does not already say.
		{"p", key.Public},
		{"expiration", strconv.FormatInt(event.ExpirationFor(opts.Expiration), 10)},
	}

	tags = append(tags, event.PlatformTags(event.TypeMarketMatch)...)

	if opts.Offer.Version == 2 {
		match.Direction = opts.Offer.Direction
		match.MakerRole = opts.Offer.MakerRole
		match.TakerRole = opts.Offer.TakerRole

		message["direction"] = string(opts.Offer.Direction)
		message["maker_role"] = opts.Offer.MakerRole
		message["taker_role"] = opts.Offer.TakerRole

		tags = append(tags, []string{"direction", string(opts.Offer.Direction)})
	} else if opts.Offer.Version != 1 {
		return event.Event{}, market.Match{}, fmt.Errorf(
			"cannot build a match for unsupported market offer version %d",
			opts.Offer.Version,
		)
	}

	//
	// The identity signs a statement about this exact match before the listing key signs
	// the match itself. That ordering is the whole privacy mechanism: until this event is
	// published, a relay has only the listing key, and this is the moment the maker commits
	// to a trade and becomes known to the taker.
	//
	covered, err := event.CanonicalJSON(message)

	if err != nil {
		return event.Event{}, market.Match{}, err
	}

	proof, err := signIdentityProof(key, opts.Offer.Maker, covered)

	if err != nil {
		return event.Event{}, market.Match{}, err
	}

	message["identity"] = proof

	canonical, err := event.CanonicalJSON(message)

	if err != nil {
		return event.Event{}, market.Match{}, err
	}

	listing, err := keys.ListingKey(key.Secret, opts.Offer.DealID)

	if err != nil {
		return event.Event{}, market.Match{}, err
	}

	built, err := signWith(opts.Offer.Maker, listing, canonical, tags, createdAt,
		event.KindMarketMatch, 0)

	if err != nil {
		return event.Event{}, market.Match{}, err
	}

	return built, match, nil
}

// ParsedMatch is a verified match with the facts a caller needs.
type ParsedMatch struct {
	market.Match
	// EventID is the match event's id.
	EventID string
	// MakerPubkey is the signer, which the protocol requires to be the offer's listing key.
	// It is not an identity: MakerIdentity is, and it is the proven one.
	MakerPubkey string
}

// ParseMatch verifies a match against the offer and take it references.
//
// The whole point of the match is that it introduces no new claims: everything in it
// can be re-derived from the two events it names, and this function re-derives all of
// it. A match that disagrees with either event on any fact is not evidence of a
// match — it is a claim about one, and this protocol does not accept claims.
func ParseMatch(
	e event.Event, offerEvent, takeEvent event.Event, now time.Time,
) (*ParsedMatch, error) {
	offer, err := ParseOffer(offerEvent, now)

	if err != nil {
		return nil, err
	}

	parsed, err := parseMatchOfferClaims(e, offerEvent, offer, now)

	if err != nil {
		return nil, err
	}

	// The take it names must be the take given, and both must be named by signed `e`
	// tags. The offer claims above already checked that the named take id is referenced.
	if parsed.TakeID != takeEvent.ID {
		return nil, fmt.Errorf("market match references a different take")
	}

	take, err := ParseTake(takeEvent, now)

	if err != nil {
		return nil, err
	}

	if take.OfferID != offer.EventID {
		return nil, fmt.Errorf("the take does not reference the offer")
	}

	if parsed.Taker != take.Taker {
		return nil, fmt.Errorf("market match taker disagrees with referenced take")
	}

	if !e.HasTag("p", take.Taker) {
		return nil, fmt.Errorf("market match does not tag taker")
	}

	if take.Direction != offer.Direction {
		return nil, fmt.Errorf("market match direction disagrees with referenced take")
	}

	if parsed.Version == 2 {
		if take.MakerRole != offer.MakerRole || take.TakerRole != offer.TakerRole {
			return nil, fmt.Errorf("market match roles disagree with referenced take")
		}
	}

	// A maker cannot seal a take before it exists.
	if e.CreatedAt < takeEvent.CreatedAt {
		return nil, fmt.Errorf("market match predates the take")
	}

	return parsed, nil
}

// parseMatchOfferClaims verifies the half of a match that names the offer and no take.
//
// A match has two halves: the offer it was sealed for and the take it accepts. Every
// claim this function checks is either the event's own signature or a restatement of
// the offer, so it holds whether or not the take's event is in the reader's evidence
// set. ParseMatch continues with the checks that need the take.
func parseMatchOfferClaims(
	e event.Event, offerEvent event.Event, offer *ListedOffer, now time.Time,
) (*ParsedMatch, error) {
	if offer == nil {
		return nil, fmt.Errorf("market match: no offer to check it against")
	}

	if err := event.Verify(e, now); err != nil {
		return nil, err
	}

	if _, err := marketEventSlot(e, event.KindMarketMatch, MatchTag); err != nil {
		return nil, fmt.Errorf("market match: %w", err)
	}

	if err := event.CheckPlatform(e, event.TypeMarketMatch); err != nil {
		return nil, fmt.Errorf("market match: %w", err)
	}

	var message map[string]any

	if err := json.Unmarshal([]byte(e.Content), &message); err != nil {
		return nil, fmt.Errorf("market match contains invalid JSON: %w", err)
	}

	//
	// The identity proof is checked before any other field is read. Everything below is a
	// claim; this is the claim that says who is making it, and a reader that parsed the rest
	// first would have already acted on fields the proof covers.
	//
	// verifyIdentityProof deletes the field, so the shape has to be read first.
	_, proven := message["identity"]

	identity, err := verifyIdentityProof(message, e.Pubkey)

	if err != nil {
		return nil, fmt.Errorf("market match: %w", err)
	}

	match, err := market.ParseMatch(message)

	if err != nil {
		return nil, err
	}

	match.MakerIdentity = identity

	//
	// The proven identity has to be the one the event addresses. Without this the proof
	// could name an identity that is nowhere in the tags, and a client that found matches by
	// the `p` tag would miss the one it is reading.
	//
	if !e.HasTag("p", identity) && !legacyMatchAuthor(e, proven, identity) {
		return nil, fmt.Errorf("market match does not tag the maker identity")
	}

	if match.CreatedAt != e.CreatedAt {
		return nil, fmt.Errorf("market match timestamp mismatch")
	}

	if match.OfferID != offerEvent.ID {
		return nil, fmt.Errorf("market match references a different offer")
	}

	references := map[string]bool{}

	for _, tag := range e.Tags {
		if len(tag) >= 2 && tag[0] == "e" {
			references[tag[1]] = true
		}
	}

	if !references[offerEvent.ID] {
		return nil, fmt.Errorf("market match does not reference the offer")
	}

	if !references[match.TakeID] {
		return nil, fmt.Errorf("market match does not reference the take")
	}

	if reference, ok := e.TagValue("d"); !ok || reference != match.SwapID {
		return nil, fmt.Errorf("market match swap_id does not match Nostr d-tag")
	}

	if e.Pubkey != offer.Maker {
		return nil, fmt.Errorf(
			"SECURITY FAILURE: market match was not signed by the original maker",
		)
	}

	// The match's maker field is the offer's author, which for a listing-key-signed
	// offer is the listing key. It is the maker the offer proves, not the identity the
	// proof reveals, and the two must not be confused.
	if match.Maker != offer.Maker {
		return nil, fmt.Errorf("market match maker mismatch")
	}

	if match.Version == 2 {
		if match.MakerRole != offer.MakerRole || match.TakerRole != offer.TakerRole {
			return nil, fmt.Errorf("market match role mismatch")
		}

		if direction, ok := e.TagValue("direction"); !ok || direction != string(offer.Direction) {
			return nil, fmt.Errorf("market match direction does not match Nostr direction tag")
		}
	}

	// The economics must be the offer's, not the match's own opinion of them.
	if match.BlakeAmount != offer.BlakeAmount {
		return nil, fmt.Errorf("match changed BLAKE terms")
	}

	if match.BTCSats != offer.BTCSats {
		return nil, fmt.Errorf("match changed BTC terms")
	}

	if e.CreatedAt >= offer.ExpiresAt {
		return nil, fmt.Errorf("market match was created at or after offer expiry")
	}

	return &ParsedMatch{
		Match: match, EventID: e.ID, MakerPubkey: e.Pubkey,
	}, nil
}

// legacyMatchAuthor reports whether this match is the shape that came before
// listing keys: a kind 1 event signed by the maker's identity itself, with no
// proof to name one.
//
// Such an event has no `p` tag for the maker because there was no derived key to
// reveal. Its author is the identity, so the tag would restate what the signature
// already proves. It is accepted only while the dual-read window is open and only
// for the old kind, so a v2 match keeps the requirement.
func legacyMatchAuthor(e event.Event, proven bool, identity string) bool {
	if !event.DualRead || proven {
		return false
	}

	if e.Kind != event.KindTextNote {
		return false
	}

	// verifyIdentityProof resolves the author as the identity when there is no
	// proof. Stating it here keeps the acceptance resting on the signature rather
	// than on the absence of a field.
	return identity == e.Pubkey
}
