// Package event is the Nostr event layer: canonical ids, construction, signing
// and verification.
//
// It is the port of nostr_event_id, build_nostr_event and verify_nostr_event.
// Every coordination message is an addressable event in 30340..30350 whose
// content is a JSON message from pkg/wire or pkg/market, whose `d` tag is the
// deal id and whose `expiration` tag is the last moment the message can matter.
// The pre-v2 shape, a kind-1 note with a `t` topic tag, is still readable and, in
// the migration window, still written: see DualRead and DualWrite.
//
// Verification here proves authorship and integrity, and deliberately also
// bounds the timestamp: a valid signature proves who signed, not when, and an
// event dated far in the future would win every "latest event" comparison and
// stay fresh forever.
package event

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gjbrr/blake-swap/pkg/keys"
)

// FutureSkewSeconds is how far ahead of local time an event may be dated.
const FutureSkewSeconds = 300

// KindTextNote is the pre-v2 kind, kept for reading and for the migration's
// dual-write window. Nothing new is published under it once DualWrite is off.
const KindTextNote uint16 = 1

// KindRelayList is NIP-65's replaceable relay list. It is not a coordination message: it
// is the document that says where this participant reads, so a second client does not
// have to be told the relays by hand.
const KindRelayList uint16 = 10002

// The addressable coordination kinds.
//
// One kind per message type, because each type is a single fact about one deal:
// an addressable kind keeps one slot per (kind, author, d), so a second message
// of the same type replaces the first instead of being reconciled with it by
// timestamp. 30340..30350 is clear of the gateway listing (30333) and the filter
// cache (3050).
const (
	KindMarketOffer  uint16 = 30340
	KindMarketTake   uint16 = 30341
	KindMarketCancel uint16 = 30342
	KindMarketMatch  uint16 = 30343

	KindSettlementOffer uint16 = 30344
	KindAccept          uint16 = 30345
	KindBlakeFunded     uint16 = 30346
	KindBTCFunded       uint16 = 30347
	KindBTCCLaimed      uint16 = 30348
	KindBlakeClaimed    uint16 = 30349
	KindBTCRefunded     uint16 = 30350
)

// Message types. They are the content's `type` field and the key of the kind
// table, and they are shared with pkg/wire and pkg/market: the settlement ones
// are wire.Kind values and the market ones are market message types.
const (
	TypeMarketOffer  = "market-offer"
	TypeMarketTake   = "market-take"
	TypeMarketCancel = "market-cancel"
	TypeMarketMatch  = "market-match"

	TypeSettlementOffer = "offer"
	TypeAccept          = "accept"
	TypeBlakeFunded     = "blake-funded"
	TypeBTCFunded       = "btc-funded"
	TypeBTCCLaimed      = "btc-claimed"
	TypeBlakeClaimed    = "blake-claimed"
	TypeBTCRefunded     = "btc-refunded"
)

// messageKinds maps every coordination message type to its addressable kind.
var messageKinds = map[string]uint16{
	TypeMarketOffer:     KindMarketOffer,
	TypeMarketTake:      KindMarketTake,
	TypeMarketCancel:    KindMarketCancel,
	TypeMarketMatch:     KindMarketMatch,
	TypeSettlementOffer: KindSettlementOffer,
	TypeAccept:          KindAccept,
	TypeBlakeFunded:     KindBlakeFunded,
	TypeBTCFunded:       KindBTCFunded,
	TypeBTCCLaimed:      KindBTCCLaimed,
	TypeBlakeClaimed:    KindBlakeClaimed,
	TypeBTCRefunded:     KindBTCRefunded,
}

// messageTopics maps every message type to the kind-1 topic it was published
// under before v2.
var messageTopics = map[string]string{
	TypeMarketOffer:     "blake-swap-market",
	TypeMarketTake:      "blake-swap-market-take",
	TypeMarketCancel:    "blake-swap-market-cancel",
	TypeMarketMatch:     "blake-swap-market-match",
	TypeSettlementOffer: "blake-swap",
	TypeAccept:          "blake-swap",
	TypeBlakeFunded:     "blake-swap",
	TypeBTCFunded:       "blake-swap",
	TypeBTCCLaimed:      "blake-swap",
	TypeBlakeClaimed:    "blake-swap",
	TypeBTCRefunded:     "blake-swap",
}

// DualRead keeps the pre-v2 kind-1 events readable. DualWrite publishes a kind-1
// twin beside every v2 message it can sign itself.
//
// The market messages are the exception: an offer, take, match or cancel is signed
// by a key derived for the listing, and a twin signed by the identity would be a
// second author claiming the same advertisement. PublishPair skips those, so the
// migration of the market is one-way: this tree reads the pre-v2 market events and
// the reference must read the v2 ones.
//
// They are the two halves of the migration in docs/PROTOCOL_V2.md: while any
// participant may still be on a kind-1 build, both shapes are read and both are
// written, with the v2 shape authoritative when both are present. Cutting over is
// setting both to false in one commit, together with removing the relay policy's
// kind-1 market rules.
var (
	DualRead  = true
	DualWrite = true
)

// KindFor returns the addressable kind of a coordination message type.
func KindFor(messageType string) (uint16, bool) {
	kind, ok := messageKinds[messageType]

	return kind, ok
}

// ProtocolKinds returns every addressable coordination kind, ascending.
func ProtocolKinds() []uint16 {
	out := make([]uint16, 0, len(messageKinds))

	for _, kind := range messageKinds {
		out = append(out, kind)
	}

	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })

	return out
}

// IsCoordinationKind reports whether a kind is one this protocol reads: an
// addressable message kind, or the legacy kind 1.
func IsCoordinationKind(kind uint16) bool {
	if kind == KindTextNote {
		return true
	}

	for _, candidate := range messageKinds {
		if candidate == kind {
			return true
		}
	}

	return false
}

// MessageKind reports whether an event carries the given message type, in the v2
// shape or in the legacy kind-1 shape.
//
// The legacy test is the topic tag plus, when the event declares one, the type
// tag: the pre-v2 market events named their type only in the content, so their
// topic tag is the only signed discriminator, while the settlement messages
// share one topic and are told apart by the type tag.
func MessageKind(e Event, messageType string) bool {
	kind, ok := messageKinds[messageType]

	if !ok {
		return false
	}

	if e.Kind == kind {
		return true
	}

	if !DualRead || e.Kind != KindTextNote {
		return false
	}

	topic, ok := TopicFor(messageType)

	if !ok || !e.HasTag(TagTopic, topic) {
		return false
	}

	if declared, ok := e.TagValue(TagType); ok {
		return declared == messageType
	}

	return true
}

// ReadingKinds is the kind set a subscription must ask for to receive one message
// type: the v2 kind, and during the migration the legacy kind as well.
func ReadingKinds(messageTypes ...string) []int {
	seen := map[uint16]bool{}
	out := make([]int, 0, len(messageTypes)+1)

	for _, messageType := range messageTypes {
		kind, ok := messageKinds[messageType]

		if !ok || seen[kind] {
			continue
		}

		seen[kind] = true

		out = append(out, int(kind))
	}

	if DualRead && !seen[KindTextNote] {
		out = append(out, int(KindTextNote))
	}

	return out
}

// ReadKinds is every kind a client must ask for when it selects by event id or by
// deal slot rather than by one message type.
//
// A by-id fetch is where a v2 event is easiest to lose: asking for kind 1 returns
// the legacy twin and never the addressable event, and the caller would conclude the
// message does not exist.
func ReadKinds() []int {
	out := make([]int, 0, len(messageKinds)+1)

	for _, kind := range ProtocolKinds() {
		out = append(out, int(kind))
	}

	if DualRead {
		out = append(out, int(KindTextNote))
	}

	return out
}

// TopicFor returns the kind-1 topic a message type was published under.
func TopicFor(messageType string) (string, bool) {
	topic, ok := messageTopics[messageType]

	return topic, ok
}

// Well-known tag names.
const (
	TagType       = "type"
	TagSwapID     = "d"
	TagTopic      = "t"
	TagDirection  = "direction"
	TagEvent      = "e"
	TagPubkey     = "p"
	TagEncryption = "encryption"
	TagExpiration = "expiration"

	//
	// The NIP-69 tags we borrow rather than invent. `y` is the platform and `z` the
	// document type; both are in the clear, so a relay can write one policy rule
	// against `y` instead of naming eleven kinds, and a client that does not know our
	// kind table can still tell our events from somebody else's.
	//
	TagNonce     = "nonce"
	TagPlatform  = "y"
	TagDocType   = "z"
	TagStatus    = "s"
	TagPublished = "published_at"
	TagExpiresAt = "expires_at"
)

// Platform is the `y` value every event of this protocol carries.
const Platform = "blake-swap"

// ExpirationGrace is how long an event outlives the moment it stops mattering.
//
// NIP-40's `expiration` is a deletion permit for the relay, so the moment it names
// has to be later than the moment the event stops being actionable. A relay that
// forgot an offer at its own expiry would delete it while a taker was still reading
// it; a day is long enough for a counterparty to come back from a weekend and short
// enough that nothing lingers.
const ExpirationGrace int64 = 24 * 60 * 60

// ExpirationFor is the NIP-40 tag value for an event that stops mattering at
// expiresAt.
func ExpirationFor(expiresAt int64) int64 { return expiresAt + ExpirationGrace }

// Well-known topic values.
const (
	TopicSwap   = "blake-swap"
	TopicMarket = "blake-swap-market"
	TopicTake   = "blake-swap-market-take"
	TopicMatch  = "blake-swap-market-match"
	TopicCancel = "blake-swap-market-cancel"
)

// Event is a Nostr event.
//
// Tags are a list of string lists, exactly as the wire carries them. The order
// of both the tags and their items is significant: it is part of the id.
type Event struct {
	ID        string     `json:"id"`
	Pubkey    string     `json:"pubkey"`
	CreatedAt int64      `json:"created_at"`
	Kind      uint16     `json:"kind"`
	Tags      [][]string `json:"tags"`
	Content   string     `json:"content"`
	Sig       string     `json:"sig"`
}

// Error is a structural or cryptographic refusal.
type Error struct{ msg string }

func (e *Error) Error() string { return e.msg }

func refuse(format string, args ...any) error {
	return &Error{msg: fmt.Sprintf(format, args...)}
}

// Serialize returns the canonical array the event id is the hash of:
//
//	[0, pubkey, created_at, kind, tags, content]
//
// It is compact, with no ASCII escaping, because that is what the protocol's
// other implementations hash.
func (e Event) Serialize() ([]byte, error) {
	array := []any{
		int64(0),
		e.Pubkey,
		e.CreatedAt,
		int64(e.Kind),
		normalizeTags(e.Tags),
		e.Content,
	}

	var buffer bytes.Buffer

	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)

	if err := encoder.Encode(array); err != nil {
		return nil, err
	}

	return unescapeLineSeparators(bytes.TrimRight(buffer.Bytes(), "\n")), nil
}

// unescapeLineSeparators rewrites the two escapes Go's encoder always emits.
//
// encoding/json escapes U+2028 and U+2029 so its output stays safe inside a
// <script>, and SetEscapeHTML(false) does not turn that off. The protocol's
// canonical form is Python's json.dumps(ensure_ascii=False), which leaves both
// runes raw, so a value containing either one hashed differently on the two
// sides. Only these two sequences are rewritten, and only when the backslash
// that begins them is not itself escaped.
func unescapeLineSeparators(encoded []byte) []byte {
	if !bytes.Contains(encoded, []byte(`\u202`)) {
		return encoded
	}

	out := make([]byte, 0, len(encoded))

	for i := 0; i < len(encoded); {
		if encoded[i] != '\\' {
			out = append(out, encoded[i])
			i++

			continue
		}

		j := i

		for j < len(encoded) && encoded[j] == '\\' {
			j++
		}

		run := j - i

		if run%2 == 1 && j+5 <= len(encoded) {
			switch string(encoded[j : j+5]) {
			case "u2028":
				out = append(out, encoded[i:j-1]...)
				out = append(out, "\u2028"...)
				i = j + 5

				continue
			case "u2029":
				out = append(out, encoded[i:j-1]...)
				out = append(out, "\u2029"...)
				i = j + 5

				continue
			}
		}

		out = append(out, encoded[i:j]...)
		i = j
	}

	return out
}

// normalizeTags makes a nil tag list encode as [] rather than null.
func normalizeTags(tags [][]string) [][]string {
	if tags == nil {
		return [][]string{}
	}

	return tags
}

// ComputeID returns the hex event id.
func (e Event) ComputeID() (string, error) {
	serialized, err := e.Serialize()

	if err != nil {
		return "", err
	}

	sum := sha256.Sum256(serialized)

	return hex.EncodeToString(sum[:]), nil
}

// Sign sets the id and signature on an event built by Build.
func Sign(e *Event, key *keys.Key) error {
	if key == nil {
		return refuse("no key to sign with")
	}

	if e.Pubkey == "" {
		e.Pubkey = key.PublicHex()
	}

	if e.Pubkey != key.PublicHex() {
		return refuse("event pubkey does not match the signing key")
	}

	if e.Kind == 0 {
		e.Kind = KindTextNote
	}

	id, err := e.ComputeID()

	if err != nil {
		return err
	}

	rawID, err := hex.DecodeString(id)

	if err != nil {
		return err
	}

	signature, err := key.Sign(rawID)

	if err != nil {
		return err
	}

	e.ID = id
	e.Sig = hex.EncodeToString(signature)

	return nil
}

// Verify checks the id, the signature, and the timestamp bound.
//
// `now` is passed in rather than read from the clock so the check is testable.
func Verify(e Event, now time.Time) error {
	if len(e.ID) != 64 || len(e.Pubkey) != 64 || len(e.Sig) != 128 {
		return refuse("nostr event has malformed id, pubkey or signature")
	}

	if !IsCoordinationKind(e.Kind) && e.Kind != KindRelayList {
		return refuse("nostr event kind %d is not a coordination kind", e.Kind)
	}

	computed, err := e.ComputeID()

	if err != nil {
		return err
	}

	if computed != e.ID {
		return refuse("nostr event ID verification failed")
	}

	signature, err := hex.DecodeString(e.Sig)

	if err != nil {
		return refuse("nostr signature is not hex")
	}

	rawID, err := hex.DecodeString(e.ID)

	if err != nil {
		return refuse("nostr event id is not hex")
	}

	valid, err := keys.VerifySchnorr(e.Pubkey, rawID, signature)

	if err != nil {
		return refuse("nostr signature verification failed: %v", err)
	}

	if !valid {
		return refuse("nostr Schnorr signature verification failed")
	}

	if e.CreatedAt > now.Unix()+FutureSkewSeconds {
		return refuse(
			"nostr event created_at is too far in the future (skew limit %ds)",
			FutureSkewSeconds,
		)
	}

	return nil
}

// TagValue returns the first value of a tag by name.
func (e Event) TagValue(name string) (string, bool) {
	for _, tag := range e.Tags {
		if len(tag) >= 2 && tag[0] == name {
			return tag[1], true
		}
	}

	return "", false
}

// HasTag reports whether a tag name/value pair is present.
func (e Event) HasTag(name, value string) bool {
	for _, tag := range e.Tags {
		if len(tag) >= 2 && tag[0] == name && tag[1] == value {
			return true
		}
	}

	return false
}

// DedupeTags removes empty tag items and refuses tags that have none, because a
// tag with no name is not addressable by any reader.
func DedupeTags(tags [][]string) ([][]string, error) {
	out := make([][]string, 0, len(tags))

	for _, tag := range tags {
		cleaned := make([]string, 0, len(tag))

		for _, item := range tag {
			if strings.TrimSpace(item) == "" {
				continue
			}

			cleaned = append(cleaned, item)
		}

		if len(cleaned) == 0 {
			return nil, refuse("nostr tag has no name")
		}

		out = append(out, cleaned)
	}

	return out, nil
}

// BuildOption configures Build.
type BuildOption func(*buildOptions)

type buildOptions struct {
	content []byte
	tags    [][]string
	now     int64
	kind    uint16
}

// WithContent sets the content bytes (a serialized protocol message).
func WithContent(content []byte) BuildOption {
	return func(o *buildOptions) { o.content = content }
}

// WithTags sets the tags. Build adds none of its own.
func WithTags(tags [][]string) BuildOption {
	return func(o *buildOptions) { o.tags = tags }
}

// WithCreatedAt overrides the timestamp, for tests and replay fixtures.
func WithCreatedAt(seconds int64) BuildOption {
	return func(o *buildOptions) { o.now = seconds }
}

// WithKind sets the event kind. Zero means the legacy kind 1.
func WithKind(kind uint16) BuildOption {
	return func(o *buildOptions) { o.kind = kind }
}

// Build constructs an unsigned event.
//
// The caller supplies the content and the tags; Sign sets the id and signature.
// Keeping construction and signing separate means a caller can inspect or
// reject an event before committing to a signature over it.
func Build(pubkey string, options ...BuildOption) (Event, error) {
	opts := buildOptions{now: time.Now().Unix()}

	for _, option := range options {
		option(&opts)
	}

	//
	// A relay list is a tag-only document: NIP-65 defines it with no content, and refusing
	// an empty body would make this client unable to read or write one.
	//
	if len(opts.content) == 0 && opts.kind != KindRelayList {
		return Event{}, refuse("event content is empty")
	}

	tags := opts.tags

	kind := opts.kind

	if kind == 0 {
		kind = KindTextNote
	}

	// Sort a copy? No: tag order is part of the id, so it is preserved exactly
	// as the caller gave it.
	event := Event{
		Pubkey:    pubkey,
		CreatedAt: opts.now,
		Kind:      kind,
		Tags:      normalizeTags(tags),
		Content:   string(opts.content),
	}

	return event, nil
}

// CoordinationTags are the tags every settlement message carries.
//
// `d` is the deal id and is what makes the event addressable; `type` is read
// before the content is decrypted, so a receiver knows what an event claims to
// be before it can read it. The kind-1 `t` topic tag is gone: the kind carries
// the type now.
func CoordinationTags(swapID, messageType string) [][]string {
	tags := [][]string{
		{TagSwapID, swapID},
		{TagType, messageType},
	}

	return append(tags, PlatformTags(messageType)...)
}

// PlatformTags are the `y` and `z` tags: which platform wrote the event and which
// document type it is.
func PlatformTags(messageType string) [][]string {
	return [][]string{
		{TagPlatform, Platform},
		{TagDocType, messageType},
	}
}

// CheckPlatform refuses an event whose platform tags name something else.
//
// The tags are optional on read. An event published before they existed, or by
// another implementation, is still a valid message and must not be refused for
// lacking a tag it predates. When one is present it has to agree with what the event
// claims to be: a `z` that disagrees with the kind is how one document type would be
// smuggled in as another.
func CheckPlatform(e Event, messageType string) error {
	if value, ok := e.TagValue(TagPlatform); ok && value != Platform {
		return refuse("event is tagged y=%q, not this platform", value)
	}

	if value, ok := e.TagValue(TagDocType); ok && value != messageType {
		return refuse("event is tagged z=%q, not a %s", value, messageType)
	}

	return nil
}

// ExpirationTag is the NIP-40 tag that tells a relay when it may forget an event.
func ExpirationTag(seconds int64) []string {
	return []string{TagExpiration, strconv.FormatInt(seconds, 10)}
}

// Expiration reads the NIP-40 tag.
func Expiration(e Event) (int64, bool) {
	value, ok := e.TagValue(TagExpiration)

	if !ok {
		return 0, false
	}

	seconds, err := strconv.ParseInt(value, 10, 64)

	if err != nil {
		return 0, false
	}

	return seconds, true
}

// RequireExpiration refuses a v2 event with no readable expiration tag.
//
// A v2 message that does not say when it stops mattering is malformed by
// construction: the relay would keep it for ever, which is the behaviour this
// protocol is moving away from. Legacy kind-1 events carry no tag and are still
// accepted while DualRead is on.
func RequireExpiration(e Event) error {
	if e.Kind == KindTextNote {
		return nil
	}

	if _, ok := Expiration(e); !ok {
		return refuse("kind %d event has no readable expiration tag", e.Kind)
	}

	return nil
}

// contentType reads the `type` field of a plaintext protocol message.
func contentType(content string) (string, bool) {
	var message struct {
		Type string `json:"type"`
	}

	if err := json.Unmarshal([]byte(content), &message); err != nil {
		return "", false
	}

	return message.Type, message.Type != ""
}

// LegacyTwin builds the kind-1 event that carries the same message as a v2 event.
//
// It exists for the migration window only: a participant on the pre-v2 build
// reads kind 1 selected by a `t` topic, so a v2 message is invisible to it
// without a twin. The twin keeps the content byte for byte, drops the expiration
// tag (the old build ignores it and its presence would change nothing it reads)
// and adds the topic tag its filters select. The v2 event is authoritative when
// both are present.
func LegacyTwin(e Event, key *keys.Key) (Event, error) {
	if key == nil {
		return Event{}, refuse("a legacy twin must be signed")
	}

	messageType, ok := e.TagValue(TagType)

	if !ok {
		// A plaintext market message names its type in the content and carries no
		// type tag; an encrypted settlement message carries the tag and no readable
		// content. Either is enough to name the topic.
		if declared, found := contentType(e.Content); found {
			messageType, ok = declared, true
		}
	}

	if !ok {
		return Event{}, refuse("event names no message type to derive a legacy twin from")
	}

	topic, ok := TopicFor(messageType)

	if !ok {
		return Event{}, refuse("no legacy topic for message type %q", messageType)
	}

	tags := make([][]string, 0, len(e.Tags)+1)
	tags = append(tags, []string{TagTopic, topic})

	for _, tag := range e.Tags {
		if len(tag) >= 1 && tag[0] == TagExpiration {
			continue
		}

		copied := make([]string, len(tag))
		copy(copied, tag)

		tags = append(tags, copied)
	}

	twin := Event{
		Pubkey:    e.Pubkey,
		CreatedAt: e.CreatedAt,
		Kind:      KindTextNote,
		Tags:      tags,
		Content:   e.Content,
	}

	if err := Sign(&twin, key); err != nil {
		return Event{}, err
	}

	return twin, nil
}

// MarketTags are the tags a market offer or take carries.
func MarketTags(topic, direction string) [][]string {
	tags := [][]string{{TagTopic, topic}}

	if direction != "" {
		tags = append(tags, []string{TagDirection, direction})
	}

	return tags
}

// ReferencesTags are the tags a take or match adds to point at what it answers.
func ReferencesTags(eventIDs, pubkeys []string) [][]string {
	var tags [][]string

	for _, id := range eventIDs {
		tags = append(tags, []string{TagEvent, id})
	}

	for _, pubkey := range pubkeys {
		tags = append(tags, []string{TagPubkey, pubkey})
	}

	return tags
}

// CanonicalJSON renders a decoded message the way event content is built:
// compact, sorted keys, no escaping.
func CanonicalJSON(message any) ([]byte, error) {
	switch value := message.(type) {
	case []byte:
		return value, nil
	case string:
		return []byte(value), nil
	case map[string]any:
		return canonicalMap(value)
	default:
		encoded, err := json.Marshal(value)

		if err != nil {
			return nil, err
		}

		var asMap map[string]any

		if err := json.Unmarshal(encoded, &asMap); err != nil {
			return nil, refuse("message is not a JSON object")
		}

		return canonicalMap(asMap)
	}
}

func canonicalMap(message map[string]any) ([]byte, error) {
	// encoding/json sorts map keys, so this is already canonical; the only
	// thing to change is HTML escaping, which Python's json.dumps does not do.
	var buffer bytes.Buffer

	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)

	if err := encoder.Encode(message); err != nil {
		return nil, err
	}

	return unescapeLineSeparators(bytes.TrimRight(buffer.Bytes(), "\n")), nil
}
