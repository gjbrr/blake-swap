package relaycheck

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/gjbrr/blake-swap/pkg/amount"
	"github.com/gjbrr/blake-swap/pkg/event"
	"github.com/gjbrr/blake-swap/pkg/market"
	"github.com/gjbrr/blake-swap/pkg/marketflow"
	"github.com/gjbrr/blake-swap/pkg/nostr"
	"github.com/gjbrr/blake-swap/pkg/platform"
)

// liveRelay is the relay under test, or the check is skipped.
func liveRelay(t *testing.T) string {
	t.Helper()

	relay := RelayName()

	if relay == "" {
		t.Skip("set BLAKE_SWAP_LIVE_RELAY to check a relay")
	}

	return relay
}

// checkClient returns a client with a fresh identity for one check.
func checkClient(t *testing.T, relay string) (*nostr.Client, *nostr.Key) {
	t.Helper()

	secret := make([]byte, 32)

	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}

	key, err := nostr.NewKey(hex.EncodeToString(secret))

	if err != nil {
		t.Fatal(err)
	}

	return &nostr.Client{
		Dialer: func(ctx context.Context, raw string) (nostr.Conn, error) {
			return platform.DialWebSocket(ctx, raw)
		},
		Relays: []string{relay},
		// One minute, not the client's fifteen seconds: this check is run against a
		// relay across the public internet as well as one on the same LAN, and a
		// conformance check that fails on a slow path says nothing about the relay.
		Timeout: 60 * time.Second,
		AuthKey: key,
	}, key
}

// dealID returns a fresh 12-hex deal id, so a check never inherits a slot from a
// previous run.
func dealID(t *testing.T) string {
	t.Helper()

	raw := make([]byte, 6)

	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}

	return hex.EncodeToString(raw)
}

// listing builds one listing for a slot at a given time.
func listing(
	t *testing.T, key *nostr.Key, deal string, createdAt int64,
) event.Event {
	t.Helper()

	built, _, err := marketflow.BuildOffer(key, marketflow.BuildOfferOptions{
		BlakeAmount: amount.Blake(1_000_000),
		BTCSats:     25_000,
		Minutes:     30,
		Direction:   market.BlakeForBTC,
		CreatedAt:   createdAt,
		DealID:      deal,
	})

	if err != nil {
		t.Fatalf("build listing: %v", err)
	}

	return built
}

// TestLiveRelayHonoursTheV2Shape is the plan's section 7, read back from a relay.
func TestLiveRelayHonoursTheV2Shape(t *testing.T) {
	relay := liveRelay(t)
	ctx := context.Background()
	client, key := checkClient(t, relay)
	deal := dealID(t)

	t.Run("an addressable listing occupies its slot and carries an expiration", func(t *testing.T) {
		built := listing(t, key, deal, time.Now().Unix())

		if built.Kind != event.KindMarketOffer {
			t.Fatalf("listing kind = %d", built.Kind)
		}

		slot, _ := built.TagValue("d")

		if slot != deal {
			t.Fatalf("listing slot = %q, want %q", slot, deal)
		}

		if _, ok := event.Expiration(built); !ok {
			t.Fatal("listing carries no expiration tag")
		}

		if _, err := client.PublishPair(ctx, built, key); err != nil {
			t.Fatalf("publish listing: %v", err)
		}

		events, err := client.Fetch(ctx, nostr.Filter{
			Kinds: []int{int(event.KindMarketOffer)},
			DTags: []string{deal},
			Limit: 10,
		})

		if err != nil {
			t.Fatalf("fetch listing: %v", err)
		}

		if len(events) != 1 || events[0].ID != built.ID {
			t.Fatalf("the slot holds %d listing(s), want the one just published", len(events))
		}
	})

	t.Run("the migration twin is readable as a pre-v2 event", func(t *testing.T) {
		twins, err := client.Fetch(ctx, nostr.Filter{
			Kinds:   []int{int(event.KindTextNote)},
			Topics:  []string{marketflow.MarketTag},
			Authors: []string{key.Public},
			Limit:   10,
		})

		if err != nil {
			t.Fatalf("fetch twin: %v", err)
		}

		if len(twins) == 0 {
			t.Fatal("no kind-1 market event was found for this maker")
		}

		if _, ok := event.Expiration(twins[0]); ok {
			t.Fatal("the twin carries an expiration the pre-v2 build never read")
		}
	})

	t.Run("a newer revision replaces the older in the same slot", func(t *testing.T) {
		// One second later, because created_at is the relay's replacement order and a
		// tie between two revisions is not a test but a coin toss.
		revised := listing(t, key, deal, time.Now().Unix()+1)

		if _, err := client.PublishPair(ctx, revised, key); err != nil {
			t.Fatalf("republish listing: %v", err)
		}

		events, err := client.Fetch(ctx, nostr.Filter{
			Kinds: []int{int(event.KindMarketOffer)},
			DTags: []string{deal},
			Limit: 10,
		})

		if err != nil {
			t.Fatalf("refetch listing: %v", err)
		}

		if len(events) != 1 || events[0].ID != revised.ID {
			t.Fatalf("the slot holds %d listing(s) after a revision, want the newer one",
				len(events))
		}

		fetched, err := client.FetchMany(ctx,
			nostr.Filter{Kinds: event.ReadKinds(), Ids: []string{revised.ID}})

		if err != nil {
			t.Fatalf("fetch by id: %v", err)
		}

		if len(fetched) == 0 {
			t.Fatal("the addressable event that holds the slot is not fetchable by id")
		}
	})

	t.Run("one deal slot holds one event per kind", func(t *testing.T) {
		now := time.Now().Unix()

		settlement, err := nostr.BuildCoordinationEvent(key, deal, event.TypeSettlementOffer,
			map[string]any{
				"type":          event.TypeSettlementOffer,
				"swap_id":       deal,
				"secret_hash":   strings.Repeat("33", 32),
				"created_at":    now,
				"blake_timeout": 100,
				"btc_timeout":   100,
			}, nostr.BuildOptions{
				Mode:       nostr.ModeOff,
				CreatedAt:  now,
				Expiration: now + 3600,
			})

		if err != nil {
			t.Fatalf("build settlement offer: %v", err)
		}

		if settlement.Kind != event.KindSettlementOffer {
			t.Fatalf("settlement kind = %d", settlement.Kind)
		}

		if _, err := client.PublishPair(ctx, settlement, key); err != nil {
			t.Fatalf("publish settlement offer: %v", err)
		}

		dealEvents, err := client.Fetch(ctx, nostr.Filter{
			Kinds: event.ReadKinds(),
			DTags: []string{deal},
			Limit: 20,
		})

		if err != nil {
			t.Fatalf("fetch deal: %v", err)
		}

		counts := map[uint16]int{}

		for _, candidate := range dealEvents {
			counts[candidate.Kind]++
		}

		if counts[event.KindMarketOffer] != 1 || counts[event.KindSettlementOffer] != 1 {
			t.Fatalf("the deal slot returned %v, want one listing and one settlement offer",
				counts)
		}
	})

	t.Run("an event that has already expired is refused at ingest", func(t *testing.T) {
		now := time.Now().Unix()

		expired, err := nostr.BuildCoordinationEvent(key, deal, event.TypeAccept,
			map[string]any{
				"type":        event.TypeAccept,
				"swap_id":     deal,
				"secret_hash": strings.Repeat("44", 32),
			}, nostr.BuildOptions{
				Mode:       nostr.ModeOff,
				CreatedAt:  now,
				Expiration: now - 60,
			})

		if err != nil {
			t.Fatalf("build expired event: %v", err)
		}

		report, err := client.Publish(ctx, expired)

		if err == nil {
			t.Fatalf("the relay accepted an event that expired a minute ago (%d relay(s))",
				report.Accepted)
		}

		if !strings.Contains(report.Refusals(), "expired") {
			t.Fatalf("the refusal does not name expiration: %s", report.Refusals())
		}
	})
}

// TestLiveRelayRefusesAnUnauthenticatedPublishWithoutCallingItAccepted is the
// distinction that produced a false report in the field: a relay's challenge is not
// an acceptance, and a policy refusal is not an authentication failure.
func TestLiveRelayRefusesAnUnauthenticatedPublishWithoutCallingItAccepted(t *testing.T) {
	relay := liveRelay(t)
	ctx := context.Background()
	client, _ := checkClient(t, relay)

	// No AuthKey: an unanswerable challenge must leave the relay's own reason intact
	// when there is one.
	client.AuthKey = nil

	deal := dealID(t)

	built, err := nostr.BuildCoordinationEvent(
		mustKey(t), deal, event.TypeSettlementOffer, map[string]any{
			"type":    event.TypeSettlementOffer,
			"swap_id": deal,
		}, nostr.BuildOptions{
			Mode:       nostr.ModeOff,
			Expiration: time.Now().Unix() + 600,
		})

	if err != nil {
		t.Fatalf("build: %v", err)
	}

	report, err := client.Publish(ctx, built)

	if err == nil {
		if report.Accepted == 0 {
			t.Fatal("publish reported success with no accepting relay")
		}

		return
	}

	for _, result := range report.Relays {
		if result.AuthRequired && result.Message != nil && len(result.Message) >= 4 {
			if reason, ok := result.Message[3].(string); ok &&
				strings.HasPrefix(reason, "blocked") {
				t.Fatalf("a policy refusal was reported as an authentication demand: %s",
					reason)
			}
		}
	}
}

// mustKey builds an identity from a fixed secret, for the refusal check.
func mustKey(t *testing.T) *nostr.Key {
	t.Helper()

	key, err := nostr.NewKey(strings.Repeat("55", 32))

	if err != nil {
		t.Fatal(err)
	}

	return key
}
