package marketops

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gjbrr/blake-swap/pkg/amount"
	"github.com/gjbrr/blake-swap/pkg/market"
	"github.com/gjbrr/blake-swap/pkg/marketflow"
	"github.com/gjbrr/blake-swap/pkg/nostr"
	"github.com/gjbrr/blake-swap/pkg/platform"
	"github.com/gjbrr/blake-swap/pkg/relaystub"
)

// TestAnExpiredOfferIsRefusedWhileItIsStillOnTheRelay: the relay keeps the event and the
// taker still refuses it. Expiry is a fact about the terms a taker reads, not about
// whether a relay happened to delete the advertisement, and the two must not be allowed
// to disagree in the permissive direction.
func TestAnExpiredOfferIsRefusedWhileItIsStillOnTheRelay(t *testing.T) {
	const created = int64(1_700_000_000)

	stub, err := relaystub.New()

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(stub.Close)

	maker, err := nostr.NewKey(strings.Repeat("11", 32))

	if err != nil {
		t.Fatal(err)
	}

	offer, _, err := marketflow.BuildOffer(maker, marketflow.BuildOfferOptions{
		BlakeAmount: amount.Blake(1_000_000),
		BTCSats:     25_000,
		Minutes:     30,
		Direction:   market.BlakeForBTC,
		CreatedAt:   created,
	})

	if err != nil {
		t.Fatal(err)
	}

	stub.Inject(offer)

	pinned := time.Unix(created+4000, 0)

	env := &Env{
		Client: &nostr.Client{
			Dialer: func(ctx context.Context, url string) (nostr.Conn, error) {
				return platform.DialWebSocket(ctx, url)
			},
			Relays: []string{stub.URL},
			Cache:  nostr.NewMemoryCache(),
		},
		Identity: maker,
		Now:      func() time.Time { return pinned },
	}

	// The event is still there: the refusal below is about the terms, not about the relay.
	if events := stub.Events(); len(events) != 1 || events[0].ID != offer.ID {
		t.Fatalf("the relay holds %d event(s), want the offer", len(events))
	}

	_, err = ReadTakeSet(context.Background(), env, offer.ID, 200, nil, false, false)

	if err == nil {
		t.Fatal("an offer past its deadline was read as takeable")
	}

	if !strings.Contains(err.Error(), "expired") {
		t.Fatalf("refusal = %q, want an expiry refusal", err)
	}
}
