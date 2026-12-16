//go:build !js

package nostr_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gjbrr/blake-swap/pkg/event"
	"github.com/gjbrr/blake-swap/pkg/keys"
	"github.com/gjbrr/blake-swap/pkg/nostr"
	"github.com/gjbrr/blake-swap/pkg/platform"
	"github.com/gjbrr/blake-swap/pkg/relaystub"
)

// TestRelayListRoundTrip: the list a client publishes is the list another client reads,
// through a relay, with no shared configuration between them.
func TestRelayListRoundTrip(t *testing.T) {
	stub, err := relaystub.New()

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(stub.Close)

	key, err := nostr.NewKey(strings.Repeat("11", 32))

	if err != nil {
		t.Fatal(err)
	}

	relays := []string{"wss://relay.one", "wss://relay.two"}

	built, err := nostr.BuildRelayList(key, relays, 1_700_000_000)

	if err != nil {
		t.Fatal(err)
	}

	stub.Inject(built)

	client := &nostr.Client{
		Dialer: func(ctx context.Context, url string) (nostr.Conn, error) {
			return platform.DialWebSocket(ctx, url)
		},
		Relays: []string{stub.URL},
		Cache:  nostr.NewMemoryCache(),
	}

	found, err := nostr.FetchRelayList(context.Background(), client, key.Public)

	if err != nil {
		t.Fatal(err)
	}

	if len(found) != len(relays) {
		t.Fatalf("relays = %v, want %v", found, relays)
	}

	for i := range relays {
		if found[i] != relays[i] {
			t.Fatalf("relay %d = %q, want %q", i, found[i], relays[i])
		}
	}

	// An identity that never published a list has none, and that is an error rather than an
	// empty answer: a caller that read no list and a caller that read an empty one have
	// different next steps.
	stranger, err := nostr.NewKey(strings.Repeat("22", 32))

	if err != nil {
		t.Fatal(err)
	}

	if _, err := nostr.FetchRelayList(context.Background(), client, stranger.Public); err == nil {
		t.Fatal("a relay list was found for an identity that published none")
	}
}

// TestRelayListRefusesWhatItCannotDial: an entry this client cannot dial is a refusal, not
// a skipped line. Using the rest would answer a question the author did not ask.
func TestRelayListRefusesWhatItCannotDial(t *testing.T) {
	key, err := nostr.NewKey(strings.Repeat("11", 32))

	if err != nil {
		t.Fatal(err)
	}

	if _, err := nostr.BuildRelayList(key, []string{"https://relay.one"}, 1_700_000_000); err == nil {
		t.Fatal("a relay list with an http URL was signed")
	}

	if _, err := nostr.BuildRelayList(key, nil, 1_700_000_000); err == nil {
		t.Fatal("an empty relay list was signed")
	}

	built, err := nostr.BuildRelayList(key, []string{"wss://relay.one"}, 1_700_000_000)

	if err != nil {
		t.Fatal(err)
	}

	forged := built

	forged.Tags = [][]string{{"r", "https://relay.one"}}

	id, err := forged.ComputeID()

	if err != nil {
		t.Fatal(err)
	}

	forged.ID = id

	// The signature no longer matches, and an unsigned forgery is refused before the URL is
	// even looked at: both refusals are correct, and this checks the event is not usable.
	if _, err := nostr.ParseRelayList(forged, time.Unix(1_700_000_100, 0)); err == nil {
		t.Fatal("a relay list with an undialable entry was accepted")
	}
}

// TestParseRelayListRefusesAnotherKind: the reader checks the kind, because a tag shape that
// looks right on the wrong event is how an unrelated signed event would be read as
// configuration.
func TestParseRelayListRefusesAnotherKind(t *testing.T) {
	key, err := nostr.NewKey(strings.Repeat("11", 32))

	if err != nil {
		t.Fatal(err)
	}

	built, err := nostr.BuildRelayList(key, []string{"wss://relay.one"}, 1_700_000_000)

	if err != nil {
		t.Fatal(err)
	}

	built.Kind = event.KindSettlementOffer

	if _, err := nostr.ParseRelayList(built, time.Unix(1_700_000_100, 0)); err == nil {
		t.Fatal("an event of another kind was read as a relay list")
	}
}

// TestParseRelayListRefusesMoreThanTheCap: the writer enforces the entry cap, so the
// reader has to as well. A list of a thousand relays from a hostile relay would fan
// every later read out across all of them.
func TestParseRelayListRefusesMoreThanTheCap(t *testing.T) {
	key, err := nostr.NewKey(strings.Repeat("11", 32))

	if err != nil {
		t.Fatal(err)
	}

	built, err := nostr.BuildRelayList(key, []string{"wss://relay.one"}, 1_700_000_000)

	if err != nil {
		t.Fatal(err)
	}

	for index := 0; index <= nostr.MaxRelayListEntries; index++ {
		built.Tags = append(built.Tags, []string{"r", fmt.Sprintf("wss://relay.%d", index)})
	}

	signer, err := keys.FromSecretHex(key.Secret)

	if err != nil {
		t.Fatal(err)
	}

	if err := event.Sign(&built, signer); err != nil {
		t.Fatal(err)
	}

	if _, err := nostr.ParseRelayList(built, time.Unix(1_700_000_100, 0)); err == nil {
		t.Fatal("a relay list above the entry cap was accepted")
	}
}
