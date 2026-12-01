// Package marketflow carries the market conversation: the signed events that
// announce, take, match and cancel a trade.
//
// It sits above pkg/market, which owns the message vocabulary and the rules a
// message must satisfy, and below the engine, which decides what to do with a
// match. The split matters because the two halves fail differently: a message that
// violates the vocabulary is malformed by construction, while an event that violates
// its tags is a forgery or a mix-up — and the second kind is only detectable once the
// signature and the tags are checked against each other.
package marketflow

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/gjbrr/blake-swap/pkg/amount"
	"github.com/gjbrr/blake-swap/pkg/event"
	"github.com/gjbrr/blake-swap/pkg/keys"
	"github.com/gjbrr/blake-swap/pkg/market"
	"github.com/gjbrr/blake-swap/pkg/nostr"
)

// MarketTag identifies an event as belonging to this protocol's market.
const MarketTag = "blake-swap-market"

// BuildOfferOptions is what a maker decides.
type BuildOfferOptions struct {
	// BlakeAmount is the trade size in base units.
	BlakeAmount amount.Blake
	// BTCSats is the trade size in satoshis.
	BTCSats int64
	// Minutes is the offer's lifetime.
	Minutes int64
	// Direction is which asset the maker gives.
	Direction market.Direction
	// CreatedAt pins the event time. Zero means now.
	CreatedAt int64
	// Nonce is 8 random bytes as 16 hex characters. Empty means generated.
	Nonce string
	// DealID is the 12-hex deal identifier this listing occupies. Empty means
	// generated. It is the addressable slot (`d`) and the identifier the whole
	// deal is addressed by, so a maker republishing the same trade keeps it and a
	// maker advertising a different trade does not.
	DealID string
}

// BuildOffer builds and signs a version 2 market offer event.
//
// Version 2 makes the economic direction explicit, which version 1 could not: v1
// assumed the maker was selling BLAKE, so a taker had to infer the roles from a
// message that never said them.
func BuildOffer(key *nostr.Key, opts BuildOfferOptions) (event.Event, market.Offer, error) {
	if key == nil {
		return event.Event{}, market.Offer{}, fmt.Errorf("a market offer needs an identity")
	}

	if opts.BlakeAmount <= 0 {
		return event.Event{}, market.Offer{}, fmt.Errorf("BLAKE amount must be positive")
	}

	if opts.BTCSats <= 0 {
		return event.Event{}, market.Offer{}, fmt.Errorf("BTC sat amount must be positive")
	}

	if opts.Minutes <= 0 {
		return event.Event{}, market.Offer{}, fmt.Errorf("offer lifetime must be positive")
	}

	if _, _, err := opts.Direction.ProtocolRoles(); err != nil {
		return event.Event{}, market.Offer{}, err
	}

	createdAt := opts.CreatedAt

	if createdAt == 0 {
		createdAt = time.Now().Unix()
	}

	expiresAt := createdAt + opts.Minutes*60

	nonce := opts.Nonce

	if nonce == "" {
		generated, err := randomNonce()

		if err != nil {
			return event.Event{}, market.Offer{}, err
		}

		nonce = generated
	}

	dealID := opts.DealID

	if dealID == "" {
		generated, err := randomDealID()

		if err != nil {
			return event.Event{}, market.Offer{}, err
		}

		dealID = generated
	}

	if !dealIDPattern.MatchString(dealID) {
		return event.Event{}, market.Offer{}, fmt.Errorf(
			"deal id must be 12 lowercase hex characters",
		)
	}

	message := map[string]any{
		"type":         "market-offer",
		"version":      2,
		"base":         "BLAKE",
		"quote":        "BTC",
		"direction":    string(opts.Direction),
		"blake_amount": opts.BlakeAmount.Decimal().String(),
		"btc_sats":     opts.BTCSats,
		"created_at":   createdAt,
		"expires_at":   expiresAt,
		"nonce":        nonce,
	}

	canonical, err := event.CanonicalJSON(message)

	if err != nil {
		return event.Event{}, market.Offer{}, err
	}

	tags := [][]string{
		// The addressable slot. One listing per (maker, deal id), replaced by a newer
		// one instead of appended to: a market is a set of slots, not a log with a
		// tie-break rule.
		{"d", dealID},
		{"base", "BLAKE"},
		{"quote", "BTC"},
		{"direction", string(opts.Direction)},
		// NIP-40. An offer is a stored advertisement, and a relay that honours expiration can
		// forget it at the maker's own deadline instead of keeping a stale trade for ever. The
		// content's expires_at stays the authority; ParseOffer refuses an event whose tag and
		// content disagree, so the relay's retention cannot outlive the offer's terms.
		{"expiration", strconv.FormatInt(expiresAt, 10)},
	}

	built, err := event.Build(key.Public,
		event.WithContent(canonical), event.WithTags(tags), event.WithKind(event.KindMarketOffer))

	if err != nil {
		return event.Event{}, market.Offer{}, err
	}

	// The event time and the message time must be the same number: a parser that
	// compares them is what stops a relay from redating a signed advertisement.
	built.CreatedAt = createdAt

	id, err := built.ComputeID()

	if err != nil {
		return event.Event{}, market.Offer{}, err
	}

	built.ID = id

	signer, err := keys.FromSecretHex(key.Secret)

	if err != nil {
		return event.Event{}, market.Offer{}, err
	}

	if err := event.Sign(&built, signer); err != nil {
		return event.Event{}, market.Offer{}, err
	}

	offer := market.Offer{
		Version:     2,
		Direction:   opts.Direction,
		BlakeAmount: opts.BlakeAmount,
		BTCSats:     opts.BTCSats,
		CreatedAt:   createdAt,
		ExpiresAt:   expiresAt,
		Nonce:       nonce,
	}

	return built, offer, nil
}

// ListedOffer is a parsed offer with the event facts a caller needs.
type ListedOffer struct {
	market.Offer
	// EventID is the signed event's id.
	EventID string
	// Maker is the signer's x-only public key.
	Maker string
	// MakerRole and TakerRole are the protocol roles the direction implies.
	MakerRole string
	TakerRole string
	// DealID is the addressable slot the listing occupies, from the signed `d`
	// tag. It is empty for a pre-v2 listing, which had no slot.
	DealID string
}

// Expired reports whether the offer's lifetime has passed.
func (o ListedOffer) ExpiredAt(now int64) bool { return o.Offer.Expired(now) }

// ParseOffer verifies one market offer event and returns the offer it carries.
//
// Every check here is about the event *proving* what it claims: the signature
// proves who wrote it, and the tags must agree with the content. A valid signature
// proves authorship, not that the event belongs to this protocol or that its
// direction tag matches its direction field — and a mismatch there is how a
// mis-signed advertisement would change which side funds which chain.
func ParseOffer(e event.Event, now time.Time) (*ListedOffer, error) {
	if err := event.Verify(e, now); err != nil {
		return nil, err
	}

	dealID, err := marketEventSlot(e, event.KindMarketOffer, MarketTag)

	if err != nil {
		return nil, fmt.Errorf("market offer: %w", err)
	}

	if e.Kind == event.KindMarketOffer && !dealIDPattern.MatchString(dealID) {
		return nil, fmt.Errorf("market offer deal id must be 12 lowercase hex characters")
	}

	var message map[string]any

	if err := json.Unmarshal([]byte(e.Content), &message); err != nil {
		return nil, fmt.Errorf("market offer content is invalid JSON: %w", err)
	}

	offer, err := market.ParseOffer(message)

	if err != nil {
		return nil, err
	}

	if offer.CreatedAt != e.CreatedAt {
		return nil, fmt.Errorf("market offer created_at mismatch")
	}

	if offer.Version == 2 {
		if value, ok := e.TagValue("direction"); !ok || value != string(offer.Direction) {
			return nil, fmt.Errorf("market offer direction does not match Nostr direction tag")
		}
	}

	// The expiration tag is optional so that offers from before it existed, and from other
	// producers, still parse; when it is there it must say the same thing as the content.
	if value, ok := e.TagValue("expiration"); ok {
		if value != strconv.FormatInt(offer.ExpiresAt, 10) {
			return nil, fmt.Errorf(
				"market offer expiration tag %q does not match expires_at %d", value, offer.ExpiresAt,
			)
		}
	}

	maker, taker, err := offer.Direction.ProtocolRoles()

	if err != nil {
		return nil, err
	}

	return &ListedOffer{
		Offer:     offer,
		EventID:   e.ID,
		Maker:     e.Pubkey,
		MakerRole: maker,
		TakerRole: taker,
		DealID:    dealID,
	}, nil
}

// marketEventSlot recognises a market event in either shape and returns its
// addressable slot.
//
// A v2 event is recognised by its kind and must carry a 12-hex `d` and an
// expiration: those are what make it addressable and forgettable. A pre-v2 event
// is a kind-1 note selected by its topic tag and has no slot.
func marketEventSlot(e event.Event, kind uint16, topic string) (string, error) {
	if e.Kind == kind {
		slot, ok := e.TagValue("d")

		if !ok || slot == "" {
			return "", fmt.Errorf("addressable event has no deal id")
		}

		if err := event.RequireExpiration(e); err != nil {
			return "", err
		}

		return slot, nil
	}

	if e.Kind == event.KindTextNote && e.HasTag("t", topic) {
		//
		// A migration twin carries the addressable slot it was derived from, which is
		// how a book merges the two shapes into one entry. A genuine pre-v2 event has
		// no `d` tag and no slot at all.
		//
		if slot, present := e.TagValue("d"); present && dealIDPattern.MatchString(slot) {
			return slot, nil
		}

		return "", nil
	}

	return "", fmt.Errorf("Nostr kind %d is not this message type", e.Kind)
}

// randomDealID returns 6 random bytes as 12 lowercase hex characters.
func randomDealID() (string, error) {
	var buffer [6]byte

	if _, err := rand.Read(buffer[:]); err != nil {
		return "", err
	}

	return hex.EncodeToString(buffer[:]), nil
}

// dealIDPattern is the deal identifier the whole protocol uses: the listing's
// slot, the settlement swap id and the refund's subject.
var dealIDPattern = regexp.MustCompile(`^[0-9a-f]{12}$`)

// slotConflicts reports whether two addressable slots name different deals.
//
// Only a 12-hex slot is a deal id. A market act whose slot is a 64-hex offer id is
// the legacy fallback for an act signed without the listing in hand, and it is not
// evidence that the act is about a different deal: its `e` tag and content already
// bind it to one offer.
func slotConflicts(a, b string) bool {
	return dealIDPattern.MatchString(a) && dealIDPattern.MatchString(b) && a != b
}

// randomNonce returns 8 random bytes as hex.
//
// The nonce makes two otherwise identical advertisements distinct events, which the
// protocol needs because an event's id is its content: re-publishing the same trade
// at the same second would otherwise be the same event.
func randomNonce() (string, error) {
	var buffer [8]byte

	if _, err := rand.Read(buffer[:]); err != nil {
		return "", err
	}

	return hex.EncodeToString(buffer[:]), nil
}
