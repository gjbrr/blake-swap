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

// CancelTag and TakeTag identify the market's reply events.
const (
	CancelTag = "blake-swap-market-cancel"
	TakeTag   = "blake-swap-market-take"
)

// MarketMessageSeconds is how long a take, a cancellation or a match stays
// readable from the moment it was signed.
//
// A week, and the number is a decision rather than an arithmetic: a market act has
// to outlive the HTLCs the deal it describes can carry, so that a participant who
// comes back after a settlement can still read what was agreed, and it has to be
// no longer, because the listing itself carries the trade's own deadline and an
// expired listing is not made live again by a take that refers to it.
//
// A cancellation is the one exception to the length and not to the rule: it lives
// the same week, because its job is to keep a withdrawn listing out of view until
// the listing itself expires.
const MarketMessageSeconds = 7 * 24 * 60 * 60

// BuildCancelOptions is what a maker decides when withdrawing an offer.
type BuildCancelOptions struct {
	// OfferID is the event id of the offer being withdrawn.
	OfferID string
	// DealID is the offer's addressable slot, so the cancellation lands in the
	// same deal as the listing. Empty means the offer was not in hand: the slot
	// falls back to the offer's event id, which is still unique per offer.
	DealID string
	// ExpiresAt is the offer's own expiry. It is what the cancellation's
	// lifetime is derived from, because a cancellation has to live as long as
	// the advertisement it withdraws. Zero falls back to the act grace.
	ExpiresAt int64
	// CreatedAt pins the event time. Zero means now.
	CreatedAt int64
}

// BuildCancel builds and signs a market cancellation.
//
// A cancel names the offer by its event id rather than restating its terms, so
// there is exactly one way to say "that advertisement, not this one" — and a reader
// can check the reference against the signed `e` tag instead of trusting content.
func BuildCancel(key *nostr.Key, opts BuildCancelOptions) (event.Event, market.Cancel, error) {
	if key == nil {
		return event.Event{}, market.Cancel{}, fmt.Errorf("a market cancel needs an identity")
	}

	if len(opts.OfferID) != 64 {
		return event.Event{}, market.Cancel{}, fmt.Errorf(
			"offer_id must be a 64-character Nostr event ID",
		)
	}

	createdAt := opts.CreatedAt

	if createdAt == 0 {
		createdAt = time.Now().Unix()
	}

	slot := opts.DealID

	if slot == "" {
		slot = opts.OfferID
	}

	expiry := opts.ExpiresAt

	if expiry <= 0 {
		expiry = createdAt + MarketMessageSeconds
	}

	message := map[string]any{
		"type":       "market-cancel",
		"version":    1,
		"offer_id":   opts.OfferID,
		"created_at": createdAt,
	}

	canonical, err := event.CanonicalJSON(message)

	if err != nil {
		return event.Event{}, market.Cancel{}, err
	}

	tags := [][]string{
		{"d", slot},
		{"e", opts.OfferID},
		{"expiration", strconv.FormatInt(event.ExpirationFor(expiry), 10)},
	}

	tags = append(tags, event.PlatformTags(event.TypeMarketCancel)...)

	//
	// The cancellation is signed by the same key that signed the listing, so a reader can
	// verify it against the offer's author without knowing who the maker is. When the caller
	// does not know the listing's slot the identity signs instead, which is how a listing
	// from before listing keys is withdrawn.
	//
	pubkey := key.Public
	signer := (*keys.Key)(nil)

	if dealIDPattern.MatchString(opts.DealID) {
		listing, err := keys.ListingKey(key.Secret, opts.DealID)

		if err != nil {
			return event.Event{}, market.Cancel{}, err
		}

		pubkey, signer = listing.PublicHex(), listing
	} else {
		identity, err := keys.FromSecretHex(key.Secret)

		if err != nil {
			return event.Event{}, market.Cancel{}, err
		}

		signer = identity
	}

	built, err := signWith(pubkey, signer, canonical, tags, createdAt, event.KindMarketCancel, 0)

	if err != nil {
		return event.Event{}, market.Cancel{}, err
	}

	return built, market.Cancel{Version: 1, OfferID: opts.OfferID, CreatedAt: createdAt}, nil
}

// ParseCancel verifies a cancellation and returns what it cancels.
func ParseCancel(e event.Event, now time.Time) (*market.Cancel, error) {
	if err := event.Verify(e, now); err != nil {
		return nil, err
	}

	if _, err := marketEventSlot(e, event.KindMarketCancel, CancelTag); err != nil {
		return nil, fmt.Errorf("market cancel: %w", err)
	}

	if err := event.CheckPlatform(e, event.TypeMarketCancel); err != nil {
		return nil, fmt.Errorf("market cancel: %w", err)
	}

	var message map[string]any

	if err := json.Unmarshal([]byte(e.Content), &message); err != nil {
		return nil, fmt.Errorf("market cancel content is invalid JSON: %w", err)
	}

	cancel, err := market.ParseCancel(message)

	if err != nil {
		return nil, err
	}

	if cancel.CreatedAt != e.CreatedAt {
		return nil, fmt.Errorf("market cancel created_at mismatch")
	}

	//
	// The signed `e` tag and the content must name the same offer. Without this a
	// cancel could carry one id in its content and another in its tag, and which
	// offer it withdraws would depend on which field the reader happened to trust.
	//
	if referenced, ok := e.TagValue("e"); !ok || referenced != cancel.OfferID {
		return nil, fmt.Errorf("market cancel references a different offer than its tag")
	}

	return &cancel, nil
}

// BuildTakeOptions is what a taker decides when accepting an offer.
type BuildTakeOptions struct {
	// Offer is the parsed offer being taken.
	Offer ListedOffer
	// CreatedAt pins the event time. Zero means now.
	CreatedAt int64
	// Nonce is 8 random bytes as 16 hex characters. Empty means generated.
	Nonce string
	// PowBits is the NIP-13 work to mine into the take's id. Zero means none; a publisher that
	// talks to a real relay passes FirstContactDifficulty.
	PowBits int
}

// BuildTake builds and signs a take for one offer.
//
// The roles in a version 2 take are *derived* from the offer's direction rather than
// chosen by the taker: a taker that could name its own role could claim the side that
// funds later.
func BuildTake(key *nostr.Key, opts BuildTakeOptions) (event.Event, market.Take, error) {
	if key == nil {
		return event.Event{}, market.Take{}, fmt.Errorf("a market take needs an identity")
	}

	if opts.Offer.EventID == "" {
		return event.Event{}, market.Take{}, fmt.Errorf("a take needs an offer")
	}

	if opts.Offer.Version != 1 && opts.Offer.Version != 2 {
		return event.Event{}, market.Take{}, fmt.Errorf(
			"cannot build a take for unsupported market offer version %d",
			opts.Offer.Version,
		)
	}

	createdAt := opts.CreatedAt

	if createdAt == 0 {
		createdAt = time.Now().Unix()
	}

	nonce := opts.Nonce

	if nonce == "" {
		generated, err := randomNonce()

		if err != nil {
			return event.Event{}, market.Take{}, err
		}

		nonce = generated
	}

	take := market.Take{
		Version:     opts.Offer.Version,
		OfferID:     opts.Offer.EventID,
		Maker:       opts.Offer.Maker,
		Taker:       key.Public,
		BlakeAmount: opts.Offer.BlakeAmount,
		BTCSats:     opts.Offer.BTCSats,
		CreatedAt:   createdAt,
		Nonce:       nonce,
	}

	message := map[string]any{
		"type":         "market-take",
		"version":      opts.Offer.Version,
		"offer_id":     opts.Offer.EventID,
		"maker":        opts.Offer.Maker,
		"base":         "BLAKE",
		"quote":        "BTC",
		"blake_amount": countString(opts.Offer.BlakeAmount),
		"btc_sats":     opts.Offer.BTCSats,
		"created_at":   createdAt,
		"nonce":        nonce,
	}

	slot := opts.Offer.DealID

	if slot == "" {
		slot = opts.Offer.EventID
	}

	//
	// A take lives a week from its own signature, and always beyond the listing it
	// answers. The two rules cannot disagree in practice, because a take is only
	// accepted while its listing is live, and the week is longer than any listing
	// lifetime the market allows; the comparison is here so a longer listing cannot
	// make its takes expire first.
	//
	expiry := createdAt + MarketMessageSeconds
	if expiry < opts.Offer.ExpiresAt {
		expiry = opts.Offer.ExpiresAt
	}

	tags := [][]string{
		{"d", slot},
		{"e", opts.Offer.EventID},
		{"p", opts.Offer.Maker},
		{"expiration", strconv.FormatInt(event.ExpirationFor(expiry), 10)},
	}

	tags = append(tags, event.PlatformTags(event.TypeMarketTake)...)

	if opts.Offer.Version == 2 {
		take.Direction = opts.Offer.Direction
		take.MakerRole = opts.Offer.MakerRole
		take.TakerRole = opts.Offer.TakerRole

		message["direction"] = string(opts.Offer.Direction)
		message["taker"] = key.Public
		message["maker_role"] = opts.Offer.MakerRole
		message["taker_role"] = opts.Offer.TakerRole

		tags = append(tags, []string{"direction", string(opts.Offer.Direction)})
	}

	canonical, err := event.CanonicalJSON(message)

	if err != nil {
		return event.Event{}, market.Take{}, err
	}

	built, err := signTake(key, canonical, tags, createdAt, opts.PowBits)

	if err != nil {
		return event.Event{}, market.Take{}, err
	}

	return built, take, nil
}

// ParseTake verifies a take and returns what it accepts.
func ParseTake(e event.Event, now time.Time) (*market.Take, error) {
	if err := event.Verify(e, now); err != nil {
		return nil, err
	}

	if _, err := marketEventSlot(e, event.KindMarketTake, TakeTag); err != nil {
		return nil, fmt.Errorf("market take: %w", err)
	}

	if err := event.CheckPlatform(e, event.TypeMarketTake); err != nil {
		return nil, fmt.Errorf("market take: %w", err)
	}

	var message map[string]any

	if err := json.Unmarshal([]byte(e.Content), &message); err != nil {
		return nil, fmt.Errorf("market take content is invalid JSON: %w", err)
	}

	take, err := market.ParseTake(message)

	if err != nil {
		return nil, err
	}

	if take.CreatedAt != e.CreatedAt {
		return nil, fmt.Errorf("market take created_at mismatch")
	}

	if referenced, ok := e.TagValue("e"); !ok || referenced != take.OfferID {
		return nil, fmt.Errorf("market take references a different offer than its tag")
	}

	if maker, ok := e.TagValue("p"); !ok || maker != take.Maker {
		return nil, fmt.Errorf("market take names a different maker than its tag")
	}

	if take.Version == 2 {
		if direction, ok := e.TagValue("direction"); !ok || direction != string(take.Direction) {
			return nil, fmt.Errorf("market take direction does not match Nostr direction tag")
		}

		//
		// The roles are a function of the direction, and a take that names
		// different ones is asking for a different trade than the offer it accepts.
		// Checking the direction alone would let a take claim, say, that its taker
		// is the one who funds BLAKE.
		//
		makerRole, takerRole, err := take.Direction.ProtocolRoles()

		if err != nil {
			return nil, err
		}

		if take.MakerRole != makerRole {
			return nil, fmt.Errorf("market take maker role mismatch")
		}

		if take.TakerRole != takerRole {
			return nil, fmt.Errorf("market take taker role mismatch")
		}
	}

	// The taker is the event's author, not a field the author can choose.
	if take.Version == 2 && take.Taker != e.Pubkey {
		return nil, fmt.Errorf("market take taker is not the event author")
	}

	return &take, nil
}

// signTake signs a market take, mining the work a relay may ask of a first contact.
func signTake(
	key *nostr.Key, content []byte, tags [][]string, createdAt int64, powBits int,
) (event.Event, error) {
	signer, err := keys.FromSecretHex(key.Secret)

	if err != nil {
		return event.Event{}, err
	}

	return signWith(key.Public, signer, content, tags, createdAt, event.KindMarketTake, powBits)
}

// signEvent sets the time, signs and bounds a coordination-shaped event.
func signEvent(
	key *nostr.Key, content []byte, tags [][]string, createdAt int64, kind uint16,
) (event.Event, error) {
	signer, err := keys.FromSecretHex(key.Secret)

	if err != nil {
		return event.Event{}, err
	}

	return signWith(key.Public, signer, content, tags, createdAt, kind, 0)
}

// signWith signs an event with a key that is not a Nostr identity.
//
// A listing is signed by a key derived for it, so the pubkey and the signer are two values
// rather than one: the identity is never the author of the events a relay reads.
func signWith(
	pubkey string, signer *keys.Key, content []byte, tags [][]string, createdAt int64,
	kind uint16, powBits int,
) (event.Event, error) {
	built, err := event.Build(pubkey,
		event.WithContent(content), event.WithTags(tags), event.WithKind(kind))

	if err != nil {
		return event.Event{}, err
	}

	built.CreatedAt = createdAt

	//
	// The work is done before the signature and changes only the nonce tag, so the id mined here
	// is the id the signature will be over: `Sign` recomputes it from the same bytes.
	//
	if powBits > 0 {
		built, err = event.Mine(built, powBits)

		if err != nil {
			return event.Event{}, err
		}
	}

	if err := event.Sign(&built, signer); err != nil {
		return event.Event{}, err
	}

	return built, nil
}

// countString renders a BLAKE amount the way the wire spells it.
func countString(value amount.Blake) string { return value.Format() }
