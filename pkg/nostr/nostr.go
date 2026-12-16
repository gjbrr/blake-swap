// Package nostr is the relay side of coordination.
//
// The engine's protocol does not depend on any relay: every fact a coordination
// message carries is re-verified against a chain, and the secret never travels.
// What a relay provides is availability, so this layer's job is to be strict
// about the two things a relay cannot be trusted for — who signed an event, and
// whether the content is the thing it claims to be.
//
// The WebSocket itself is supplied by the platform. On a host that is a socket
// library; in the browser it is a JavaScript bridge, because a wasm build has no
// sockets of its own. Everything above that seam is ordinary Go and is tested
// here against scripted connections.
package nostr

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/gjbrr/blake-swap/pkg/event"
	"github.com/gjbrr/blake-swap/pkg/keys"
	"github.com/gjbrr/blake-swap/pkg/nip44"
	"github.com/gjbrr/blake-swap/pkg/platform"
)

// Conn is one WebSocket connection to a relay.
type Conn interface {
	// Send writes one text frame.
	Send(ctx context.Context, payload string) error
	// Receive reads one text frame.
	Receive(ctx context.Context) (string, error)
	Close() error
}

// Dialer opens a relay connection. It is the platform seam.
type Dialer func(ctx context.Context, url string) (Conn, error)

// Mode is the coordination confidentiality mode.
type Mode string

// The two modes. Coordination content is plaintext by default: the protocol does
// not depend on transport confidentiality, so encryption is an opt-in that
// shields the metadata as well.
const (
	// ModeOff keeps coordination content in plaintext.
	ModeOff Mode = "off"
	// ModeNIP44 encrypts every pairwise settlement message.
	ModeNIP44 Mode = "nip44_v2"
)

// EncryptionTag is the signed tag value that declares NIP-44 v2 content.
const EncryptionTag = "nip44_v2"

// ParseMode reads the configured mode.
//
// An unrecognised value is refused rather than treated as off: a participant who
// typed the mode wrong should not silently publish plaintext.
func ParseMode(raw string) (Mode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "0", "false", "no", "off":
		return ModeOff, nil
	case EncryptionTag:
		return ModeNIP44, nil
	}

	return "", fmt.Errorf(
		"BLAKE_SWAP_NOSTR_ENCRYPTION must be one of off, %s", EncryptionTag,
	)
}

// EncryptableTypes are the message types that must be encrypted when the mode is
// on.
//
// The offer is exempt in both directions: it is first contact, published before
// the maker knows the taker's identity, and NIP-44 is pairwise by construction,
// so there is no key to encrypt it to. It must also stay readable on receipt, or
// two participants could never meet.
var EncryptableTypes = map[string]bool{
	"accept":        true,
	"blake-funded":  true,
	"btc-funded":    true,
	"btc-claimed":   true,
	"blake-claimed": true,
	"btc-refunded":  true,
}

// RequiresEncryption reports whether a message type must be encrypted.
func RequiresEncryption(mode Mode, messageType string) bool {
	return mode == ModeNIP44 && EncryptableTypes[messageType]
}

// MaxEventBytes is the largest serialized event this engine will publish.
//
// Relays enforce their own limits and the useful range across public relays is
// wide. This is deliberately not an attempt to match any particular relay: it is
// a bound the engine applies before handing an event to a network it does not
// control, so a runaway content field is refused here with a clear message
// instead of being rejected by whichever relay happens to be strictest, after
// seven others accepted it.
const MaxEventBytes = 64 * 1024

// Key is the local Nostr identity.
type Key struct {
	// Secret is the private key, 32 bytes of hex.
	Secret string
	// Public is the x-only public key, 32 bytes of hex.
	Public string
}

// PublicKey returns the x-only public key, so a Key satisfies the engine's identity
// interface without an adapter.
func (k *Key) PublicKey() string { return k.Public }

// NewKey derives the identity from a private key.
func NewKey(secretHex string) (*Key, error) {
	secret, err := keys.FromSecretHex(secretHex)

	if err != nil {
		return nil, err
	}

	return &Key{Secret: secretHex, Public: secret.PublicHex()}, nil
}

// BuildOptions says how one event is built.
type BuildOptions struct {
	// Mode is the confidentiality mode.
	Mode Mode
	// PeerPubkey is the counterparty's x-only key. It is required whenever the
	// message must be encrypted: encryption to nobody is a plaintext message
	// wearing a tag.
	PeerPubkey string
	// CreatedAt is the event time. Zero means now.
	CreatedAt int64
	// Expiration is the unix second after which the message cannot matter. A
	// settlement message published without one is refused: the relay would keep
	// it for ever, which is the behaviour docs/PROTOCOL_V2.md removes. The tag
	// written is event.ExpirationFor(Expiration): the relay may forget the event
	// once it has stopped mattering, and not while a counterparty is still acting
	// on it.
	Expiration int64
}

// BuildCoordinationEvent builds and signs one coordination event.
//
// The content is either the canonical JSON of the message or its NIP-44
// payload, and when it is encrypted the signed tags say so. The tag has to be
// inside the signature: a relay that could add or remove it could turn an
// encrypted message into an unreadable one, or claim one is encrypted when it is
// not.
func BuildCoordinationEvent(
	key *Key,
	swapID, messageType string,
	message map[string]any,
	opts BuildOptions,
) (event.Event, error) {
	if key == nil {
		return event.Event{}, fmt.Errorf("a coordination event needs an identity")
	}

	if swapID == "" || messageType == "" {
		return event.Event{}, fmt.Errorf("a coordination event needs a swap id and a type")
	}

	kind, ok := event.KindFor(messageType)

	if !ok {
		return event.Event{}, fmt.Errorf("no coordination kind for message type %q", messageType)
	}

	if opts.Expiration <= 0 {
		return event.Event{}, fmt.Errorf(
			"a %s message needs an expiration: a coordination event that never "+
				"stops mattering is the behaviour this protocol removes", messageType,
		)
	}

	canonical, err := event.CanonicalJSON(message)

	if err != nil {
		return event.Event{}, err
	}

	tags := append(event.CoordinationTags(swapID, messageType),
		event.ExpirationTag(event.ExpirationFor(opts.Expiration)))
	content := canonical

	if RequiresEncryption(opts.Mode, messageType) {
		if opts.PeerPubkey == "" {
			return event.Event{}, fmt.Errorf(
				"SECURITY FAILURE: no pinned counterparty Nostr identity to encrypt to",
			)
		}

		secret, err := keys.FromSecretHex(key.Secret)

		if err != nil {
			return event.Event{}, err
		}

		peer, err := hex.DecodeString(opts.PeerPubkey)

		if err != nil {
			return event.Event{}, fmt.Errorf(
				"counterparty Nostr identity must be 32 bytes of hex",
			)
		}

		conversationKey, err := nip44.ConversationKey(secret.Secret(), peer)

		if err != nil {
			return event.Event{}, err
		}

		//
		// The nonce comes from the platform's source rather than the library default:
		// on wasm the default is the runtime's entropy, which pkg/keys refuses to rely
		// on for secret material. WebCrypto is what platform.ReadRandom uses there.
		//
		nonce := make([]byte, nip44.NonceSize)

		if _, err := platform.ReadRandom(nonce); err != nil {
			return event.Event{}, fmt.Errorf("nip44 nonce: %w", err)
		}

		encrypted, err := nip44.Encrypt(conversationKey, canonical, nonce)

		if err != nil {
			return event.Event{}, err
		}

		content = []byte(encrypted)
		tags = append(tags, []string{"encryption", EncryptionTag})
	}

	built, err := event.Build(key.Public,
		event.WithContent(content), event.WithTags(tags), event.WithKind(kind))

	if err != nil {
		return event.Event{}, err
	}

	if opts.CreatedAt != 0 {
		built.CreatedAt = opts.CreatedAt

		// Recompute the id, because the time is part of it.
		id, err := built.ComputeID()

		if err != nil {
			return event.Event{}, err
		}

		built.ID = id
	}

	signer, err := keys.FromSecretHex(key.Secret)

	if err != nil {
		return event.Event{}, err
	}

	if err := event.Sign(&built, signer); err != nil {
		return event.Event{}, err
	}

	if err := checkPublishableSize(built); err != nil {
		return event.Event{}, err
	}

	return built, nil
}

// checkPublishableSize refuses an event a relay would not take.
func checkPublishableSize(e event.Event) error {
	serialized, err := json.Marshal(e)

	if err != nil {
		return err
	}

	if len(serialized) > MaxEventBytes {
		return fmt.Errorf(
			"event is %d bytes, above the %d-byte limit (BLAKE_SWAP_MAX_EVENT_BYTES)",
			len(serialized), MaxEventBytes,
		)
	}

	return nil
}

// EventEncryption reads the encryption an event declares.
func EventEncryption(e event.Event) (string, bool) {
	return e.TagValue("encryption")
}

// EventMessageType reads the coordination type an event declares.
//
// It is read from the signed tag rather than from the content, because the
// content may be unreadable until the right key is known — and a receiver must
// decide what the event claims to be before it can decide whether it can read it.
func EventMessageType(e event.Event) (string, bool) {
	return e.TagValue("type")
}

// DecodeContent is the coordination message inside a verified event.
//
// The event is expected to be the counterparty's: the conversation key is
// derived from the local secret and the event's author, which is the pair that
// encrypted it. Decoding one's own event derives (own, own) and fails to
// authenticate, which is why the engine never feeds itself here.
//
// It returns nil, nil when the event is simply not the one being looked for (a
// different swap or type, or content that does not parse). It returns an error
// when the *declared* encryption cannot be honoured, because that is a security
// condition and not a relay artefact:
//
//   - the event declares nip44_v2 and we cannot read it;
//   - the content looks encrypted but declares nothing, while we require
//     encryption;
//   - the event is plaintext while we require encryption, which is a downgrade.
func DecodeContent(
	key *Key,
	e event.Event,
	swapID, messageType string,
	mode Mode,
) (map[string]any, error) {
	if key == nil {
		return nil, fmt.Errorf("decoding coordination content needs an identity")
	}

	//
	// Filter by the event's own signed type first. The encryption policy is
	// keyed on the message type being looked for, and applying it before this
	// filter would make an unrelated plaintext event look like a downgrade of a
	// settlement message.
	//
	if declaredType, ok := EventMessageType(e); !ok || declaredType != messageType {
		return nil, nil
	}

	declared, hasDeclaration := EventEncryption(e)
	raw := e.Content

	if raw == "" {
		return nil, nil
	}

	var payload []byte

	if hasDeclaration {
		if declared != EncryptionTag {
			return nil, fmt.Errorf(
				"SECURITY FAILURE: coordination event declares an unsupported encryption %q",
				declared,
			)
		}

		if mode != ModeNIP44 {
			return nil, fmt.Errorf(
				"SECURITY FAILURE: coordination event is encrypted but " +
					"BLAKE_SWAP_NOSTR_ENCRYPTION is not enabled; refusing to guess at its content",
			)
		}

		secret, err := keys.FromSecretHex(key.Secret)

		if err != nil {
			return nil, err
		}

		peer, err := hex.DecodeString(e.Pubkey)

		if err != nil {
			return nil, fmt.Errorf("event pubkey must be 32 bytes of hex")
		}

		conversationKey, err := nip44.ConversationKey(secret.Secret(), peer)

		if err != nil {
			return nil, err
		}

		plaintext, err := nip44.Decrypt(conversationKey, raw)

		if err != nil {
			return nil, fmt.Errorf(
				"SECURITY FAILURE: coordination event declares %s but did not decrypt: %w",
				EncryptionTag, err,
			)
		}

		payload = []byte(plaintext)
	} else {
		if nip44.LooksEncrypted(raw) {
			//
			// A payload with no encryption tag. Either the sender is
			// misconfigured or something is stripping the tag; both are refused
			// rather than treated as plaintext.
			//
			return nil, fmt.Errorf(
				"SECURITY FAILURE: coordination content looks like a %s payload "+
					"but carries no encryption tag", EncryptionTag,
			)
		}

		if RequiresEncryption(mode, messageType) {
			return nil, fmt.Errorf(
				"SECURITY FAILURE: refusing a plaintext coordination event while "+
					"BLAKE_SWAP_NOSTR_ENCRYPTION=%s is required (downgrade attempt)",
				EncryptionTag,
			)
		}

		payload = []byte(raw)
	}

	//
	// A signed content with a repeated key means one thing to this reader and
	// another to a reader that keeps the first value, so it is refused rather
	// than resolved last-wins.
	//
	if err := event.DuplicateKey(payload); err != nil {
		if hasDeclaration {
			return nil, fmt.Errorf("SECURITY FAILURE: coordination content: %w", err)
		}

		return nil, nil
	}

	var message map[string]any

	if err := json.Unmarshal(payload, &message); err != nil {
		if hasDeclaration {
			return nil, fmt.Errorf(
				"SECURITY FAILURE: decrypted coordination content is not a JSON message: %w",
				err,
			)
		}

		return nil, nil
	}

	if message == nil {
		return nil, nil
	}

	if message["swap_id"] != swapID || message["type"] != messageType {
		return nil, nil
	}

	return message, nil
}

// Filter is a NIP-01 subscription filter, reduced to the shapes coordination uses.
type Filter struct {
	Kinds   []int
	Authors []string
	// Ids selects specific events, which is how one event is fetched by id when the
	// caller already knows which event it wants.
	Ids []string
	// ETags selects events referencing given event ids. It is how every reply to one
	// offer is asked for: a take names the offer it accepts in its `e` tag.
	ETags []string
	// PTags selects events addressing given public keys. A match addresses the taker
	// this way, which is how one participant's inbox is asked for.
	PTags []string
	DTags []string
	// Topics selects the `#t` tags. A market read is selected this way: an offer,
	// a cancellation and a match are all kind 1 and are told apart by their topic.
	Topics []string
	Limit  int
}

// Matches reports whether one event satisfies this filter.
//
// The relay applies these rules, and so must anything that stands in for one: an event that
// a subscription would not have returned must not be treated as if it had. The rule is
// conjunctive across the fields that are set and disjunctive within each — an event matches
// when it satisfies every constraint the filter expresses.
func (f Filter) Matches(e event.Event) bool {
	if !f.matchesField(f.Kinds, int(e.Kind)) {
		return false
	}

	if !f.matchesString(f.Authors, e.Pubkey) {
		return false
	}

	if !f.matchesString(f.Ids, e.ID) {
		return false
	}

	if !f.matchesTag(f.ETags, e, "e") {
		return false
	}

	if !f.matchesTag(f.PTags, e, "p") {
		return false
	}

	if !f.matchesTag(f.DTags, e, "d") {
		return false
	}

	return f.matchesTag(f.Topics, e, "t")
}

// matchesField applies an integer selection, treating an empty selection as no constraint.
func (f Filter) matchesField(selection []int, value int) bool {
	if len(selection) == 0 {
		return true
	}

	for _, candidate := range selection {
		if candidate == value {
			return true
		}
	}

	return false
}

// matchesString applies a string selection, treating an empty selection as no constraint.
func (f Filter) matchesString(selection []string, value string) bool {
	if len(selection) == 0 {
		return true
	}

	for _, candidate := range selection {
		if candidate == value {
			return true
		}
	}

	return false
}

// matchesTag applies a tag selection: at least one of the named values must be present.
func (f Filter) matchesTag(selection []string, e event.Event, tag string) bool {
	if len(selection) == 0 {
		return true
	}

	for _, candidate := range selection {
		if e.HasTag(tag, candidate) {
			return true
		}
	}

	return false
}

// request renders the filter as a subscription object.
func (f Filter) request() map[string]any {
	object := map[string]any{}

	// A filter with no kinds is a filter on ids or tags alone, which is legal, but only if
	// the field is absent: "kinds": null is malformed and a relay is right to refuse it.
	if len(f.Kinds) > 0 {
		object["kinds"] = f.Kinds
	}

	if len(f.Authors) > 0 {
		object["authors"] = f.Authors
	}

	if len(f.Ids) > 0 {
		object["ids"] = f.Ids
	}

	if len(f.ETags) > 0 {
		object["#e"] = f.ETags
	}

	if len(f.PTags) > 0 {
		object["#p"] = f.PTags
	}

	if len(f.DTags) > 0 {
		object["#d"] = f.DTags
	}

	if len(f.Topics) > 0 {
		object["#t"] = f.Topics
	}

	if f.Limit > 0 {
		object["limit"] = f.Limit
	}

	return object
}

// RelayResult is one relay's answer to a publish.
type RelayResult struct {
	Relay        string
	Accepted     bool
	AuthRequired bool
	Message      []any
	Err          error
}

// Report is the result of publishing to every configured relay.
type Report struct {
	EventID  string
	Relays   []RelayResult
	Accepted int
}

// AcceptedRelays lists the relays that took the event.
func (r Report) AcceptedRelays() []string {
	var accepted []string

	for _, relay := range r.Relays {
		if relay.Accepted {
			accepted = append(accepted, relay.Relay)
		}
	}

	sort.Strings(accepted)

	return accepted
}

// Client publishes and queries coordination events.
type Client struct {
	// Dialer opens relay connections.
	Dialer Dialer
	// Relays are the configured relay URLs.
	Relays []string
	// Timeout bounds each connection and read. Zero means DefaultTimeout.
	Timeout time.Duration
	// DialTimeout bounds the connect alone. Zero means Timeout.
	//
	// It is separate because a connect has a different failure mode from a read: it
	// completes in milliseconds or not at all, and on a single-threaded runtime it can be
	// held up by work that is not network at all. A client that shares its thread with a
	// chain sync needs the larger budget; a headless client does not.
	DialTimeout time.Duration
	// Cache keeps our own signed events before any relay sees them. It is
	// optional.
	Cache Cache
	// Now is the clock used to verify events. Zero means time.Now.
	Now func() time.Time
	// AuthKey answers a relay's NIP-42 challenge. A relay may challenge any
	// connection, and one that requires authentication refuses what we publish
	// until we answer; without a key the refusal is reported instead of being
	// mistaken for a policy rejection of the event itself.
	AuthKey *Key
}

// kindAuth is the NIP-42 authentication event kind.
const kindAuth uint16 = 22242

// DefaultTimeout bounds one relay interaction.
const DefaultTimeout = 15 * time.Second

func (c *Client) timeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}

	return DefaultTimeout
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}

	return time.Now()
}

// Publish sends one signed event to every configured relay.
//
// The event is cached before it is offered to any relay: our own exact signed
// event is the only copy we can be sure of, and a relay's acceptance is not a
// storage guarantee. One accepting relay is enough; zero is an error, because an
// event nobody holds is an event the counterparty will never see.
func (c *Client) Publish(ctx context.Context, e event.Event) (Report, error) {
	if len(c.Relays) == 0 {
		return Report{}, fmt.Errorf("no Nostr relays configured")
	}

	if err := checkPublishableSize(e); err != nil {
		return Report{}, err
	}

	if err := event.Verify(e, c.now()); err != nil {
		return Report{}, fmt.Errorf("refusing to publish an event that does not verify: %w", err)
	}

	if c.Cache != nil {
		if err := c.Cache.Put(ctx, e); err != nil {
			return Report{}, err
		}
	}

	report := Report{EventID: e.ID}

	for _, relay := range c.Relays {
		result := c.publishToRelay(ctx, relay, e)

		if result.Accepted {
			report.Accepted++
		}

		report.Relays = append(report.Relays, result)
	}

	if report.Accepted == 0 {
		//
		// The relays' own words, not a summary of them. "No relay accepted the event" is
		// the same sentence for a policy refusal, an authentication demand and a dead
		// socket, and the first of those is the one an operator can act on.
		//
		return report, fmt.Errorf("no configured relay accepted the event: %s", report.Refusals())
	}

	return report, nil
}

// PublishPair publishes an event and, while the migration's dual write is on, the
// kind-1 twin a pre-v2 participant can read.
//
// The returned report is the addressable event's: the twin is the same message in
// the old envelope, so a relay rejecting one and accepting the other is not a
// partial publish. A kind-1 event needs no twin.
func (c *Client) PublishPair(ctx context.Context, e event.Event, key *Key) (Report, error) {
	report, err := c.Publish(ctx, e)

	if err != nil {
		return report, err
	}

	if !event.DualWrite || e.Kind == event.KindTextNote {
		return report, nil
	}

	if key == nil {
		return report, fmt.Errorf("a legacy twin needs the signing identity")
	}

	//
	// A twin is the same message in the old envelope, signed by the same key as the event.
	// This call only holds the identity, so it can twin what the identity signed and nothing
	// else: a listing is signed by a key derived for it, and a twin signed by the identity
	// would be a second event claiming to be the same advertisement from another author.
	//
	if e.Pubkey != key.Public {
		return report, nil
	}

	signer, err := keys.FromSecretHex(key.Secret)

	if err != nil {
		return report, err
	}

	twin, err := event.LegacyTwin(e, signer)

	if err != nil {
		return report, err
	}

	if _, err := c.Publish(ctx, twin); err != nil {
		return report, err
	}

	return report, nil
}

// publishToRelay sends one event and waits for its acknowledgement.
func (c *Client) publishToRelay(ctx context.Context, relay string, e event.Event) RelayResult {
	result := RelayResult{Relay: relay}

	conn, err := c.dial(ctx, relay)

	if err != nil {
		result.Err = err

		return result
	}

	defer func() { _ = conn.Close() }()

	payload, err := json.Marshal([]any{"EVENT", e})

	if err != nil {
		result.Err = err

		return result
	}

	attemptCtx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()

	if err := conn.Send(attemptCtx, string(payload)); err != nil {
		result.Err = err

		return result
	}

	authAttempted := false
	authID := ""
	authenticated := false
	resends := 0

	for {
		raw, err := conn.Receive(attemptCtx)

		if err != nil {
			result.Err = err

			return result
		}

		frame, err := parseFrame(raw)

		if err != nil {
			result.Err = err

			return result
		}

		if len(frame) == 0 {
			continue
		}

		switch frame[0] {
		case "AUTH":
			//
			// A challenge is not an acceptance and it is not a refusal: it is a
			// request. Answering it is what a relay that requires authentication
			// needs, and ignoring it while continuing to read is what a relay that
			// challenges every connection but requires nothing needs. Either way the
			// OK frame is still coming.
			//
			//
			// A challenge is only an authentication failure when it cannot be
			// answered. Reporting every challenge as "auth required" is how a relay's
			// real refusal, "this relay does not accept kind 30340", gets replaced by
			// a claim about authentication that the operator cannot act on.
			//
			if c.AuthKey == nil {
				result.AuthRequired = true
				result.Message = frame
			}

			if c.AuthKey == nil || authAttempted || len(frame) < 2 {
				continue
			}

			challenge, _ := frame[1].(string)

			authAttempted = true

			//
			// The challenge is answered without blocking on its verdict: the relay
			// may acknowledge this event before it acknowledges the AUTH, and a
			// reader that stopped to wait for one would throw the other away.
			//
			id, err := c.sendAuth(attemptCtx, conn, relay, challenge)

			if err != nil {
				result.Err = err

				continue
			}

			authID = id
		case "OK":
			if len(frame) >= 3 && frame[1] == authID && authID != "" {
				accepted, _ := frame[2].(bool)

				if accepted {
					authenticated = true
				} else {
					result.Err = fmt.Errorf(
						"this relay refused the authentication event: %v", frame,
					)
				}

				continue
			}

			if len(frame) >= 3 && frame[1] == e.ID {
				accepted, _ := frame[2].(bool)

				//
				// A refusal that names authentication after we have authenticated is
				// a race the relay lost: the event was read before the AUTH was. One
				// resend settles it, because the connection is authenticated now.
				//
				//
				// The refusal is reported with the relay's own words unless it blames
				// authentication we could not provide.
				//
				if !accepted && !authenticated && mentionsAuth(frame) {
					result.AuthRequired = true
				}

				if !accepted && authenticated && resends == 0 && mentionsAuth(frame) {
					resends++

					if err := conn.Send(attemptCtx, string(payload)); err != nil {
						result.Err = err

						return result
					}

					continue
				}

				result.Accepted = accepted
				result.Message = frame

				return result
			}
		case "NOTICE":
			result.Message = frame
		}
	}
}

// sendAuth answers one NIP-42 challenge and returns the id of the event it sent.
//
// The event is signed by the client's AuthKey and names the relay it was dialed at,
// because a relay checks the tag against its own URL: an identity that could answer
// a challenge meant for another relay would be reusable across relays, which is what
// the tag exists to prevent. Its verdict is read by the caller's frame loop, not here:
// one reader per connection is what keeps a relay's acknowledgements in order.
func (c *Client) sendAuth(ctx context.Context, conn Conn, relay, challenge string) (string, error) {
	if c.AuthKey == nil {
		return "", fmt.Errorf("this relay asked for authentication and no identity is configured")
	}

	if challenge == "" {
		return "", fmt.Errorf("this relay asked for authentication without a challenge")
	}

	signer, err := keys.FromSecretHex(c.AuthKey.Secret)

	if err != nil {
		return "", err
	}

	auth := event.Event{
		Pubkey:    c.AuthKey.Public,
		CreatedAt: c.now().Unix(),
		Kind:      kindAuth,
		Tags:      [][]string{{"relay", relay}, {"challenge", challenge}},
	}

	if err := event.Sign(&auth, signer); err != nil {
		return "", err
	}

	payload, err := json.Marshal([]any{"AUTH", auth})

	if err != nil {
		return "", err
	}

	if err := conn.Send(ctx, string(payload)); err != nil {
		return "", err
	}

	return auth.ID, nil
}

// mentionsAuth reports whether a relay's OK text blames authentication.
func mentionsAuth(frame []any) bool {
	for _, item := range frame {
		if text, ok := item.(string); ok && strings.Contains(text, "auth-required") {
			return true
		}
	}

	return false
}

// Fetch queries every relay and returns the distinct events that verified.
//
// Relays and their contents are untrusted, so an event that does not verify is
// dropped rather than reported: a single relay can otherwise pretend to be the
// counterparty. One relay answering is enough to proceed; none answering is an
// error, because "no message" and "no relay" are different conditions.
func (c *Client) Fetch(ctx context.Context, filter Filter) ([]event.Event, error) {
	return c.FetchMany(ctx, filter)
}

// FetchMany queries every relay for several filters in one subscription each.
//
// A market read is three questions at once — offers, cancellations and matches — and
// asking them over one connection is not an optimisation: three separate reads can
// straddle a cancellation and report a marketplace that never existed at any instant.
// The reference engine issues them the same way, as one REQ carrying three filters.
func (c *Client) FetchMany(ctx context.Context, filters ...Filter) ([]event.Event, error) {
	report, err := c.FetchReport(ctx, filters...)

	if err != nil {
		return nil, err
	}

	return report.Events, nil
}

// FetchReport is what one multi-filter read found, and how much of the network
// answered.
//
// The counts are not decoration: a market view that read two of three relays is a
// different claim about the world from one that read all three, and a caller that
// wants to say so needs the numbers. Locations answers the other question a caller
// has about evidence — not how many but which, because "found on one relay" and
// "found on all of them" are different evidence about the same event.
type FetchReport struct {
	// Events are the distinct events that verified, newest first.
	Events []event.Event
	// Answered is how many relays answered, and Relays how many were asked.
	Answered int
	Relays   int
	// Locations is every relay that served one event, by event id.
	Locations map[string][]string
	// Errors is why a relay did not answer, by relay URL. "No relay answered" is a
	// report; this is the reason, and without it a caller can only tell the operator
	// that something failed somewhere between here and the relay.
	Errors map[string]string
}

// matchesAnyFilter reports whether any one of the filters would have returned the event.
func matchesAnyFilter(candidate event.Event, filters []Filter) bool {
	for _, filter := range filters {
		if filter.Matches(candidate) {
			return true
		}
	}

	return false
}

// FetchReport queries every relay for several filters and reports the union.
func (c *Client) FetchReport(ctx context.Context, filters ...Filter) (FetchReport, error) {
	if len(c.Relays) == 0 {
		return FetchReport{}, fmt.Errorf("no Nostr relays configured")
	}

	if len(filters) == 0 {
		return FetchReport{}, fmt.Errorf("no filters to fetch")
	}

	byID := map[string]event.Event{}
	locations := map[string][]string{}
	failures := map[string]string{}
	answered := 0

	for _, relay := range c.Relays {
		events, err := c.fetchFromRelay(ctx, relay, filters...)

		// One retry, for the same reason the head's sync has one: a relay under load can
		// miss a single request's window and answer the next one, and a read is a question,
		// so asking twice is safe. A relay that is down costs the budget twice, which is
		// the price of not reporting a busy relay as an empty one.
		if err != nil {
			events, err = c.fetchFromRelay(ctx, relay, filters...)
		}

		if err != nil {
			failures[relay] = err.Error()

			continue
		}

		answered++

		for _, candidate := range events {
			if candidate.ID == "" {
				continue
			}

			// An event already accepted from another relay only gains a second
			// source: its signature is its identity, so it cannot have changed.
			if _, seen := byID[candidate.ID]; seen {
				if !hasRelay(locations[candidate.ID], relay) {
					locations[candidate.ID] = append(locations[candidate.ID], relay)
				}

				continue
			}

			//
			// A relay may answer a REQ with anything; the subscription is a
			// request, not a guarantee. Without this check a hostile relay widens
			// every read it answers, and for the relay-list read that means a
			// stranger's list can be taken for the author's.
			//
			if !matchesAnyFilter(candidate, filters) {
				continue
			}

			if err := event.Verify(candidate, c.now()); err != nil {
				continue
			}

			byID[candidate.ID] = candidate
			locations[candidate.ID] = append(locations[candidate.ID], relay)
		}
	}

	if answered == 0 {
		return FetchReport{}, fmt.Errorf("Could not query any configured Nostr relay: %s",
			failureText(failures))
	}

	events := make([]event.Event, 0, len(byID))

	for _, e := range byID {
		events = append(events, e)
	}

	// Newest first, with the id as a deterministic tie-break: two events can
	// share a timestamp, and picking arbitrarily would make the result depend on
	// map iteration order.
	sort.Slice(events, func(i, j int) bool {
		if events[i].CreatedAt != events[j].CreatedAt {
			return events[i].CreatedAt > events[j].CreatedAt
		}

		return events[i].ID < events[j].ID
	})

	return FetchReport{
		Events: events, Answered: answered, Relays: len(c.Relays), Locations: locations,
		Errors: failures,
	}, nil
}

// failureText renders the relay errors as one deterministic sentence.
//
// Deterministic matters: the map is unordered, and an error that varies between two runs
// of the same failure is an error a person has to read twice.
func failureText(failures map[string]string) string {
	if len(failures) == 0 {
		return "no relay was asked"
	}

	urls := make([]string, 0, len(failures))

	for url := range failures {
		urls = append(urls, url)
	}

	sort.Strings(urls)

	parts := make([]string, 0, len(urls))

	for _, url := range urls {
		parts = append(parts, url+": "+failures[url])
	}

	return strings.Join(parts, "; ")
}

// hasRelay reports whether a relay is already listed as a source.
func hasRelay(relays []string, relay string) bool {
	for _, known := range relays {
		if known == relay {
			return true
		}
	}

	return false
}

// maxSubscriptionEvents bounds one subscription's reply. The filter's Limit is
// advisory, so a relay is free to send more; the caller parses and keeps what it
// is given, which is the whole answer held in memory.
const maxSubscriptionEvents = 4096

// maxSubscriptionBytes bounds one subscription's payload. MaxEventBytes bounds one
// event; a relay that ignores the limit can still send 4096 of them, so the reply as a
// whole is bounded too.
const maxSubscriptionBytes = 16 * 1024 * 1024

// fetchFromRelay opens a subscription, reads until EOSE and closes it.
func (c *Client) fetchFromRelay(ctx context.Context, relay string, filters ...Filter) ([]event.Event, error) {
	conn, err := c.dial(ctx, relay)

	if err != nil {
		return nil, err
	}

	defer func() { _ = conn.Close() }()

	attemptCtx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()

	subscription := "blake-swap-" + randomSuffix()

	frame := make([]any, 0, 2+len(filters))
	frame = append(frame, "REQ", subscription)

	for _, filter := range filters {
		frame = append(frame, filter.request())
	}

	request, err := json.Marshal(frame)

	if err != nil {
		return nil, err
	}

	if err := conn.Send(attemptCtx, string(request)); err != nil {
		return nil, err
	}

	var (
		events []event.Event
		total  int
	)

	for {
		raw, err := conn.Receive(attemptCtx)

		if err != nil {
			return events, err
		}

		frame, err := parseFrame(raw)

		if err != nil {
			return events, err
		}

		//
		// A read can be challenged as well: a relay that authenticated the
		// connection for one reason still expects the answer here, and a REQ it
		// refuses for want of one arrives as CLOSED, which reads like an empty
		// result to anyone who was not listening for the reason.
		//
		if len(frame) >= 2 && frame[0] == "AUTH" {
			if c.AuthKey != nil {
				challenge, _ := frame[1].(string)

				if _, err := c.sendAuth(attemptCtx, conn, relay, challenge); err != nil {
					return events, err
				}
			}

			continue
		}

		//
		// A relay that will not answer has two ways to say so, and both read as an empty
		// result to a client that only listens for its own subscription: a NOTICE with the
		// reason, and a CLOSED naming the subscription. Swallowing either turns a policy
		// refusal into a fifteen second timeout, which is the one answer nobody can act on.
		//
		if len(frame) >= 2 && frame[0] == "NOTICE" {
			if text, ok := frame[1].(string); ok {
				return events, fmt.Errorf("relay notice: %s", text)
			}
		}

		if len(frame) < 2 || frame[1] != subscription {
			continue
		}

		switch frame[0] {
		case "CLOSED":
			if len(frame) >= 3 {
				if reason, ok := frame[2].(string); ok {
					return events, fmt.Errorf("relay closed the subscription: %s", reason)
				}
			}

			return events, fmt.Errorf("relay closed the subscription")

		case "EVENT":
			if len(frame) < 3 {
				continue
			}

			encoded, err := json.Marshal(frame[2])

			if err != nil {
				continue
			}

			var candidate event.Event

			if err := json.Unmarshal(encoded, &candidate); err != nil {
				continue
			}

			//
			// The frame cap is one message. A relay is one subscription away
			// from a multi-gigabyte allocation if that is the only bound: 4096
			// events of 8 MB each is 32 GB. Both the event and the running
			// total are capped here.
			//
			if len(encoded) > MaxEventBytes {
				return events, fmt.Errorf(
					"relay sent an event of %d bytes for one subscription, above the "+
						"%d-byte limit", len(encoded), MaxEventBytes,
				)
			}

			total += len(encoded)

			if total > maxSubscriptionBytes {
				return events, fmt.Errorf(
					"relay sent more than %d bytes for one subscription",
					maxSubscriptionBytes,
				)
			}

			// Filter.Limit is advisory. A relay that ignores it and streams
			// events is bounded here rather than parsed and held in full.
			if len(events) >= maxSubscriptionEvents {
				return events, fmt.Errorf(
					"relay sent more than %d events for one subscription",
					maxSubscriptionEvents,
				)
			}

			events = append(events, candidate)
		case "EOSE":
			close, err := json.Marshal([]any{"CLOSE", subscription})

			if err == nil {
				_ = conn.Send(attemptCtx, string(close))
			}

			return events, nil
		}
	}
}

// dial opens a connection with the client's dial budget.
func (c *Client) dial(ctx context.Context, relay string) (Conn, error) {
	if c.Dialer == nil {
		return nil, fmt.Errorf("no relay dialer configured")
	}

	budget := c.DialTimeout

	if budget <= 0 {
		budget = c.timeout()
	}

	dialCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	return c.Dialer(dialCtx, relay)
}

// parseFrame decodes one relay frame.
func parseFrame(raw string) ([]any, error) {
	var frame []any

	if err := json.Unmarshal([]byte(raw), &frame); err != nil {
		return nil, fmt.Errorf("relay sent a frame that is not a JSON array: %w", err)
	}

	return frame, nil
}

// Refusals is one line per relay saying why it did not take the event.
//
// An OK false carries the relay's reason in its fourth element, and an AUTH frame means the
// relay wanted authentication before it would even look. Both are reported as they arrived,
// because the difference decides whether the fix is a policy, a key or a connection.
// reasonFrom reads the reason field of a relay's OK message.
func reasonFrom(value any) string {
	text, ok := value.(string)

	if !ok {
		return ""
	}

	return text
}

func (r Report) Refusals() string {
	parts := make([]string, 0, len(r.Relays))

	for _, relay := range r.Relays {
		if relay.Accepted {
			continue
		}

		//
		// The relay's own reason decides first. A connection can be challenged for
		// authentication and still refuse the write for a policy reason, and reporting the
		// challenge sends an operator to a setting that is not the problem: a proof-of-work
		// refusal was being printed as "asked for authentication".
		//
		switch {
		case len(relay.Message) >= 4 && reasonFrom(relay.Message[3]) != "":
			parts = append(parts, relay.Relay+" ("+reasonFrom(relay.Message[3])+")")
		case relay.Err != nil:
			parts = append(parts, relay.Relay+" ("+relay.Err.Error()+")")
		case relay.AuthRequired:
			parts = append(parts, relay.Relay+" (asked for authentication)")
		case len(relay.Message) >= 4:
			parts = append(parts, relay.Relay+" (rejected without a reason)")
		case len(relay.Message) > 0:
			parts = append(parts, relay.Relay+" ("+fmt.Sprint(relay.Message[0])+")")
		default:
			parts = append(parts, relay.Relay+" (no answer)")
		}
	}

	if len(parts) == 0 {
		return "no relay was tried"
	}

	return strings.Join(parts, "; ")
}
