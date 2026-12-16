package nostr

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/gjbrr/blake-swap/pkg/event"
	"github.com/gjbrr/blake-swap/pkg/keys"
)

// A relay list is the one event in this protocol whose whole content is its tags. That is
// NIP-65's kind 10002: one replaceable event per identity, carrying an `r` tag per relay.
// It exists here because the market had a relay in the vault and a relay in the head plan,
// which are two answers to one question. Publishing the list once means a second client of
// the same participant finds the relays without being told again.
const (
	// MaxRelayListEntries bounds one published list. A client that listed a hundred relays
	// would be choosing a network instead of describing where it reads.
	MaxRelayListEntries = 20
)

// BuildRelayList signs a NIP-65 relay list.
//
// Only `read` relays are written, and with no marker, which means read and write: a
// participant that reads a market has to be able to publish into it, and a list split into
// two halves would be a second way for a client to guess wrong.
func BuildRelayList(key *Key, relays []string, createdAt int64) (event.Event, error) {
	if key == nil {
		return event.Event{}, fmt.Errorf("a relay list needs an identity")
	}

	if len(relays) == 0 {
		return event.Event{}, fmt.Errorf("a relay list needs at least one relay")
	}

	if len(relays) > MaxRelayListEntries {
		return event.Event{}, fmt.Errorf("a relay list of %d exceeds the %d allowed",
			len(relays), MaxRelayListEntries)
	}

	tags := make([][]string, 0, len(relays))

	for _, relay := range relays {
		if !RelayURL(relay) {
			return event.Event{}, fmt.Errorf("a relay must be a ws:// or wss:// URL: %s", relay)
		}

		tags = append(tags, []string{"r", relay})
	}

	built, err := event.Build(key.Public,
		event.WithContent([]byte("")), event.WithTags(tags), event.WithKind(event.KindRelayList))

	if err != nil {
		return event.Event{}, err
	}

	if createdAt != 0 {
		built.CreatedAt = createdAt
	}

	signer, err := keys.FromSecretHex(key.Secret)

	if err != nil {
		return event.Event{}, err
	}

	if err := event.Sign(&built, signer); err != nil {
		return event.Event{}, err
	}

	return built, nil
}

// ParseRelayList reads the relays out of a kind 10002 event.
//
// A malformed entry is refused rather than skipped: a list with one unreadable relay is a
// list whose author meant something this client cannot honour, and quietly using the rest
// would answer a question the author did not ask.
func ParseRelayList(e event.Event, now time.Time) ([]string, error) {
	if err := event.Verify(e, now); err != nil {
		return nil, err
	}

	if e.Kind != event.KindRelayList {
		return nil, fmt.Errorf("Nostr kind %d is not a relay list", e.Kind)
	}

	var relays []string

	seen := map[string]bool{}

	for _, tag := range e.Tags {
		if len(tag) < 2 || tag[0] != "r" {
			continue
		}

		if !RelayURL(tag[1]) {
			return nil, fmt.Errorf("relay list entry %q is not a ws:// or wss:// URL", tag[1])
		}

		if seen[tag[1]] {
			continue
		}

		seen[tag[1]] = true
		relays = append(relays, tag[1])

		if len(relays) > MaxRelayListEntries {
			return nil, fmt.Errorf(
				"relay list names more than %d relays", MaxRelayListEntries,
			)
		}
	}

	if len(relays) == 0 {
		return nil, fmt.Errorf("relay list names no relays")
	}

	return relays, nil
}

// FetchRelayList reads one identity's published relay list.
//
// The client it is called with decides where the look happens, so a bootstrap read asks
// the default relay and a configured read asks the configured ones.
func FetchRelayList(ctx context.Context, client *Client, author string) ([]string, error) {
	if client == nil {
		return nil, fmt.Errorf("a relay list read needs a client")
	}

	if len(author) != 64 {
		return nil, fmt.Errorf("a relay list read needs the identity's 64-character public key")
	}

	events, err := client.Fetch(ctx, Filter{
		Kinds:   []int{int(event.KindRelayList)},
		Authors: []string{author},
		Limit:   1,
	})

	if err != nil {
		return nil, err
	}

	//
	// The filter asks for the author, but a relay answers what it likes. Take the
	// first event the author actually signed: a list signed by somebody else is
	// that person's preference, and adopting it would let a hostile default relay
	// choose where this client reads and writes.
	//
	for _, candidate := range events {
		if candidate.Pubkey != author {
			continue
		}

		return ParseRelayList(candidate, time.Now())
	}

	return nil, fmt.Errorf("no relay list published by %s", author)
}

// RelayURL reports whether a string is a relay URL this client will dial.
func RelayURL(candidate string) bool {
	if !strings.HasPrefix(candidate, "ws://") && !strings.HasPrefix(candidate, "wss://") {
		return false
	}

	return len(candidate) > len("ws://") && !strings.ContainsAny(candidate, " \t\n")
}
