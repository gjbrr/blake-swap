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

// FirstContactDifficulty is the NIP-13 work this client mines before publishing an offer or a
// take.
//
// It is the one anti-spam cost a sender cannot avoid by opening another connection, which is why
// it is asked for at the two kinds an outsider can write into the market without being invited:
// 30340 and 30341. Twelve bits is 4096 hashes: tens of milliseconds on a host, a fraction of a
// second in the browser worker, and four thousand hashes per event for a flood. It buys a sender
// nothing and costs a flood everything at volume, which is the whole shape of the trade.
//
// The number is a constant here and a rule in the relay's policy. Both sides have to agree, so a
// change is a deployment in one order: raise this, ship the client, then raise the rule.
const FirstContactDifficulty = 12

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
	// PowBits is the NIP-13 work to mine into the listing's id. Zero means none, which is what a
	// test wants; a publisher that talks to a real relay passes FirstContactDifficulty.
	PowBits int
	// Nonce is 8 random bytes as 16 hex characters. Empty means generated.
	Nonce string
	// DealID is the 12-hex deal identifier this listing occupies. Empty means
	// generated. It is the addressable slot (`d`) and the identifier the whole
	// deal is addressed by, so a maker republishing the same trade keeps it and a
	// maker advertising a different trade does not.
	DealID string
	// Status is the listing's state. Empty means pending: a new listing is pending
	// until something happens to it.
	Status market.Status
	// PublishedAt is when the listing was first published. Zero means CreatedAt,
	// which is right for a first publication and wrong for a republish: a republish
	// that moved this field would reset the age of the offer and make an old listing
	// look new.
	PublishedAt int64
	// ExpiresAt pins the deadline. Zero means CreatedAt plus Minutes. A republish
	// pins it, because a state change does not buy the offer more time.
	ExpiresAt int64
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

	if opts.Minutes <= 0 && opts.ExpiresAt == 0 {
		return event.Event{}, market.Offer{}, fmt.Errorf("offer lifetime must be positive")
	}

	if _, _, err := opts.Direction.ProtocolRoles(); err != nil {
		return event.Event{}, market.Offer{}, err
	}

	createdAt := opts.CreatedAt

	if createdAt == 0 {
		createdAt = time.Now().Unix()
	}

	status := opts.Status

	if status == "" {
		status = market.StatusPending
	}

	if _, err := market.ParseStatus(string(status)); err != nil {
		return event.Event{}, market.Offer{}, err
	}

	publishedAt := opts.PublishedAt

	if publishedAt == 0 {
		publishedAt = createdAt
	}

	if publishedAt > createdAt {
		return event.Event{}, market.Offer{}, fmt.Errorf(
			"an offer cannot be published after it was created",
		)
	}

	expiresAt := opts.ExpiresAt

	if expiresAt == 0 {
		expiresAt = createdAt + opts.Minutes*60
	}

	//
	// The invariant is against the first publication, not against this event. A
	// listing republished to report its own expiry is signed after its terms ran
	// out on purpose; what must never happen is a listing whose deadline precedes the
	// moment it was first offered.
	//
	if expiresAt <= publishedAt {
		return event.Event{}, market.Offer{}, fmt.Errorf(
			"offer lifetime must be positive",
		)
	}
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
		"published_at": publishedAt,
		"expires_at":   expiresAt,
		"nonce":        nonce,
	}

	canonical, err := event.CanonicalJSON(message)

	if err != nil {
		return event.Event{}, market.Offer{}, err
	}

	//
	// Retention follows the later of the terms and this signature. A listing
	// republished to report its own expiry is signed after its terms ended, and a
	// relay that honoured a tag in the past would drop the event at ingest, which is
	// exactly the report nobody would ever read.
	//
	retention := expiresAt

	if createdAt > retention {
		retention = createdAt
	}

	tags := [][]string{
		// The addressable slot. One listing per (maker, deal id), replaced by a newer
		// one instead of appended to: a market is a set of slots, not a log with a
		// tie-break rule.
		{"d", dealID},
		{"base", "BLAKE"},
		{"quote", "BTC"},
		{"direction", string(opts.Direction)},
	}

	// NIP-69's `y`/`z`, then the listing's state. The status is a tag rather than a
	// content field because it is the one thing that changes on a republish, and the
	// content is what the terms are: rewriting the content to move a state would
	// rewrite the terms with it.
	tags = append(tags, event.PlatformTags(event.TypeMarketOffer)...)
	tags = append(tags, []string{event.TagStatus, string(status)})

	// NIP-40. An offer is a stored advertisement, and a relay that honours expiration
	// can forget it after the maker's own deadline instead of keeping a stale trade for
	// ever. The content's expires_at stays the authority; ParseOffer cross-checks the tag
	// against it, so the relay's retention can neither cut the offer short nor outlive it
	// by more than the grace.
	tags = append(tags, event.ExpirationTag(event.ExpirationFor(retention)))

	//
	// The listing is signed by a key derived for this listing, not by the identity. A relay
	// that saw the identity here would hold one key for every offer the maker ever posted,
	// and the book would be a history of one person's advertising.
	//
	listing, err := keys.ListingKey(key.Secret, dealID)

	if err != nil {
		return event.Event{}, market.Offer{}, err
	}

	built, err := event.Build(listing.PublicHex(),
		event.WithContent(canonical), event.WithTags(tags), event.WithKind(event.KindMarketOffer))

	if err != nil {
		return event.Event{}, market.Offer{}, err
	}

	// The event time and the message time must be the same number: a parser that
	// compares them is what stops a relay from redating a signed advertisement.
	built.CreatedAt = createdAt

	if opts.PowBits > 0 {
		built, err = event.Mine(built, opts.PowBits)

		if err != nil {
			return event.Event{}, market.Offer{}, err
		}
	}

	if err := event.Sign(&built, listing); err != nil {
		return event.Event{}, market.Offer{}, err
	}

	offer := market.Offer{
		Version:     2,
		Direction:   opts.Direction,
		BlakeAmount: opts.BlakeAmount,
		BTCSats:     opts.BTCSats,
		CreatedAt:   createdAt,
		PublishedAt: publishedAt,
		ExpiresAt:   expiresAt,
		Nonce:       nonce,
	}

	return built, offer, nil
}

// RepublishOfferOptions is one state change on an existing listing.
type RepublishOfferOptions struct {
	// Offer is the listing as it currently stands.
	Offer ListedOffer
	// Status is the state the maker is moving it to.
	Status market.Status
	// CreatedAt pins the event time. Zero means now.
	CreatedAt int64
}

// RepublishOffer signs the same listing in a new state.
//
// The terms, the deal id, the nonce and published_at carry over unchanged and the
// deadline is not extended: a republish reports what happened to a listing, it does
// not re-advertise it, and an extension would let a maker hold a slot for ever by
// reporting on it.
//
// Only the maker may republish, and the check is not decoration: an event signed by
// another key lands in a different addressable slot, so it is a second listing rather
// than a state change, and the maker's listing would stay pending while a stranger's
// copy said otherwise.
func RepublishOffer(
	key *nostr.Key, opts RepublishOfferOptions,
) (event.Event, market.Offer, error) {
	if key == nil {
		return event.Event{}, market.Offer{}, fmt.Errorf("a market offer needs an identity")
	}

	if opts.Offer.EventID == "" {
		return event.Event{}, market.Offer{}, fmt.Errorf("a republish needs an offer")
	}

	if opts.Offer.Version != 2 || opts.Offer.DealID == "" {
		return event.Event{}, market.Offer{}, fmt.Errorf(
			"a listing from before the addressable slot has no slot to republish in",
		)
	}

	//
	// The republish has to land in the same slot, which means the same signing key. A
	// listing signed by the identity itself predates listing keys, and signing it again
	// would move it to a second slot instead of replacing the first, so it is refused here
	// rather than duplicated.
	//
	listing, err := keys.ListingKey(key.Secret, opts.Offer.DealID)

	if err != nil {
		return event.Event{}, market.Offer{}, err
	}

	if listing.PublicHex() != opts.Offer.Maker {
		return event.Event{}, market.Offer{}, fmt.Errorf(
			"SECURITY FAILURE: only the key that signed a listing may republish it",
		)
	}

	if !market.CanTransition(opts.Offer.Status, opts.Status) {
		return event.Event{}, market.Offer{}, fmt.Errorf(
			"a listing cannot move from %s to %s", opts.Offer.Status, opts.Status,
		)
	}

	return BuildOffer(key, BuildOfferOptions{
		BlakeAmount: opts.Offer.BlakeAmount,
		BTCSats:     opts.Offer.BTCSats,
		Direction:   opts.Offer.Direction,
		CreatedAt:   opts.CreatedAt,
		Nonce:       opts.Offer.Nonce,
		DealID:      opts.Offer.DealID,
		Status:      opts.Status,
		PublishedAt: opts.Offer.Age(),
		ExpiresAt:   opts.Offer.ExpiresAt,
		// A republished listing is still a 30340 event, so it carries the same work the rule
		// asks of a fresh one. Leaving it out would make every status transition fail the
		// moment the relay starts enforcing.
		PowBits: FirstContactDifficulty,
	})
}

// SigningKey is the Nostr key that signs one listing.
//
// It is derived from the identity and the listing's deal id, and it is returned in the shape a
// publisher takes because publishing also writes the migration's kind-1 twin: a twin has to
// be signed by the same key as the event it mirrors, and only this key can do that for a
// listing.
func SigningKey(identity *nostr.Key, dealID string) (*nostr.Key, error) {
	if identity == nil {
		return nil, fmt.Errorf("a listing key needs an identity")
	}

	secret, err := keys.ListingSecretHex(identity.Secret, dealID)

	if err != nil {
		return nil, err
	}

	return nostr.NewKey(secret)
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
	// Status is the listing's state from the signed `s` tag, or pending when the
	// event predates the tag.
	Status market.Status
}

// Expired reports whether the offer's lifetime has passed.
func (o ListedOffer) ExpiredAt(now int64) bool { return o.Offer.Expired(now) }

// OwnedBy reports whether this identity holds the listing.
//
// Two things count as holding it: the listing key derived from the identity and the deal
// id, which is how every listing is signed now, and the identity itself, which is how a
// listing from before listing keys was signed. The second case is not a loophole: the
// signature proves the same person either way, and refusing it would strand the older
// listing rather than protect anything.
func (o ListedOffer) OwnedBy(identity *nostr.Key) bool {
	if identity == nil || o.Maker == "" {
		return false
	}

	if o.DealID != "" {
		if listing, err := keys.ListingKey(identity.Secret, o.DealID); err == nil {
			if listing.PublicHex() == o.Maker {
				return true
			}
		}
	}

	return o.Maker == identity.Public
}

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

	//
	// An offer carries no identity proof. A proof published with the listing would be the
	// link the listing key exists to break: everybody reads the offer, so a pubkey inside it
	// is a pubkey on the relay. The maker's identity is revealed by the match instead, and a
	// content field claiming one here is refused rather than ignored, because a reader that
	// found it would be tempted to trust it.
	//
	if _, present := message["identity"]; present {
		return nil, fmt.Errorf(
			"market offer carries an identity proof: a listing proves its maker by signing a match, not by publishing a name",
		)
	}

	offer, err := market.ParseOffer(message)

	if err != nil {
		return nil, err
	}

	if offer.CreatedAt != e.CreatedAt {
		return nil, fmt.Errorf("market offer created_at mismatch")
	}

	if err := event.CheckPlatform(e, event.TypeMarketOffer); err != nil {
		return nil, fmt.Errorf("market offer: %w", err)
	}

	status, err := offerStatus(e)

	if err != nil {
		return nil, err
	}

	if offer.Version == 2 {
		if value, ok := e.TagValue("direction"); !ok || value != string(offer.Direction) {
			return nil, fmt.Errorf("market offer direction does not match Nostr direction tag")
		}
	}

	// The expiration tag is optional so that offers from before it existed, and from other
	// producers, still parse. When it is there it must not cut the offer short: the tag is a
	// deletion permit, and a relay that dropped the event before expires_at would hide a live
	// trade. It must not outlive the terms by more than the grace either, or the event would
	// sit on relays after every client had stopped acting on it.
	if value, ok := e.TagValue("expiration"); ok {
		retention, err := strconv.ParseInt(value, 10, 64)

		if err != nil {
			return nil, fmt.Errorf("market offer expiration tag %q is not a number", value)
		}

		if retention < offer.ExpiresAt {
			return nil, fmt.Errorf(
				"market offer expiration %d is before expires_at %d", retention, offer.ExpiresAt,
			)
		}

		longest := offer.CreatedAt
		if offer.ExpiresAt > longest {
			longest = offer.ExpiresAt
		}

		if retention > event.ExpirationFor(longest) {
			return nil, fmt.Errorf(
				"market offer expiration %d outlives expires_at %d by more than the grace",
				retention, offer.ExpiresAt,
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
		Status:    status,
	}, nil
}

// offerStatus reads the listing's `s` tag in NIP-69's vocabulary.
//
// Absent means pending: every offer published before the tag existed was published
// to be taken, and reading it as anything else would hide it. A value outside the
// five is refused rather than ignored, and a swap state string is the case that
// matters: a client that accepted BLAKE_FUNDED here would be treating a deal's state
// as a listing's state, which is the confusion the two vocabularies exist to
// prevent.
func offerStatus(e event.Event) (market.Status, error) {
	value, ok := e.TagValue(event.TagStatus)

	if !ok {
		return market.StatusPending, nil
	}

	status, err := market.ParseStatus(value)

	if err != nil {
		return "", fmt.Errorf(
			"market offer has unknown status %q: a listing is pending, in-progress, "+
				"success, canceled or expired, and a swap state is not a listing state",
			value,
		)
	}

	return status, nil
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
