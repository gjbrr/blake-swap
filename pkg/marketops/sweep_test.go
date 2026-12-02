package marketops

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gjbrr/blake-swap/pkg/amount"
	"github.com/gjbrr/blake-swap/pkg/event"
	"github.com/gjbrr/blake-swap/pkg/market"
	"github.com/gjbrr/blake-swap/pkg/marketflow"
	"github.com/gjbrr/blake-swap/pkg/model"
	"github.com/gjbrr/blake-swap/pkg/nostr"
	"github.com/gjbrr/blake-swap/pkg/platform"
	"github.com/gjbrr/blake-swap/pkg/relaystub"
	"github.com/gjbrr/blake-swap/pkg/state"
	"github.com/gjbrr/blake-swap/pkg/store"
)

// fixedRecords is a store that answers Load for the records a test names.
//
// The sweep only reads: it asks what happened to the deal a listing became, and the
// answer is the maker's own durable record. Everything else in the interface is
// embedded and unused, which is what keeps the test about the sweep.
type fixedRecords struct {
	store.Store

	records map[string]*model.Swap
}

func (f *fixedRecords) Load(_ context.Context, swapID string) (*model.Swap, error) {
	if record, ok := f.records[swapID]; ok {
		return record, nil
	}

	return nil, store.ErrNotFound
}

// sweepFixture is one maker, one listing and one loopback relay.
type sweepFixture struct {
	env     *Env
	stub    *relaystub.Stub
	maker   *nostr.Key
	listing event.Event
	now     int64
}

// newSweepFixture publishes one listing at a fixed time and pins the clock.
func newSweepFixture(
	t *testing.T,
	status market.Status,
	createdAt, now int64,
	records map[string]*model.Swap,
) *sweepFixture {
	t.Helper()

	stub, err := relaystub.New()

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(stub.Close)

	key, err := nostr.NewKey(strings.Repeat("11", 32))

	if err != nil {
		t.Fatal(err)
	}

	listing, _, err := marketflow.BuildOffer(key, marketflow.BuildOfferOptions{
		BlakeAmount: amount.Blake(1_000_000),
		BTCSats:     25_000,
		Minutes:     30,
		Direction:   market.BlakeForBTC,
		Status:      status,
		CreatedAt:   createdAt,
		DealID:      "0123456789ab",
	})

	if err != nil {
		t.Fatal(err)
	}

	stub.Inject(listing)

	pinned := time.Unix(now, 0)

	env := &Env{
		Client: &nostr.Client{
			Dialer: func(ctx context.Context, url string) (nostr.Conn, error) {
				return platform.DialWebSocket(ctx, url)
			},
			Relays: []string{stub.URL},
			Cache:  nostr.NewMemoryCache(),
		},
		Identity: key,
		Records:  &fixedRecords{records: records},
		Now:      func() time.Time { return pinned },
	}

	return &sweepFixture{
		env: env, stub: stub, maker: key, listing: listing, now: now,
	}
}

// book reads what the relay holds and derives the market state from it.
func (f *sweepFixture) book(t *testing.T) []marketflow.Entry {
	t.Helper()

	entries, err := marketflow.Book(f.stub.Events(), time.Unix(f.now, 0))

	if err != nil {
		t.Fatal(err)
	}

	return entries
}

// TestSweepExpiresAListingThatRanOut: the listing is still on the relay after its
// deadline, so the status is the only thing that says it cannot be taken. The sweep
// publishes it, and the republished event says expired while still carrying the original
// deadline and age.
func TestSweepExpiresAListingThatRanOut(t *testing.T) {
	const created = int64(1_700_000_000)

	fixture := newSweepFixture(t, market.StatusPending, created, created+4000, nil)

	statuses, err := SweepListings(context.Background(), fixture.env, fixture.book(t))

	if err != nil {
		t.Fatal(err)
	}

	if len(statuses) != 1 || statuses[0].Err != "" {
		t.Fatalf("sweep = %+v, want one clean republish", statuses)
	}

	if statuses[0].To != market.StatusExpired {
		t.Fatalf("status = %s, want expired", statuses[0].To)
	}

	listed, err := marketflow.ParseOffer(statuses[0].Published, time.Unix(fixture.now, 0))

	if err != nil {
		t.Fatalf("the republished listing did not parse: %v", err)
	}

	if listed.Status != market.StatusExpired {
		t.Fatalf("republished status = %s", listed.Status)
	}

	if listed.ExpiresAt != created+30*60 || listed.Age() != created {
		t.Fatalf("the republish moved the terms: expires_at %d, published_at %d",
			listed.ExpiresAt, listed.Age())
	}

	// The old event is still on the relay, and the book must now read expired from the
	// newer one in the same slot.
	entries, err := marketflow.Book(fixture.stub.Events(), time.Unix(fixture.now, 0))

	if err != nil {
		t.Fatal(err)
	}

	if len(entries) != 1 || entries[0].State != market.StatusExpired {
		t.Fatalf("book = %+v, want one expired listing", entries)
	}
}

// TestSweepSettlesAnInProgressListing: a deal that reached COMPLETE is reported as
// success by the maker, which is the only party that knows how its own deal ended.
func TestSweepSettlesAnInProgressListing(t *testing.T) {
	const created = int64(1_700_000_000)

	records := map[string]*model.Swap{
		"0123456789ab": {SwapID: "0123456789ab", State: state.Complete},
	}

	fixture := newSweepFixture(t, market.StatusInProgress, created, created+600, records)

	statuses, err := SweepListings(context.Background(), fixture.env, fixture.book(t))

	if err != nil {
		t.Fatal(err)
	}

	if len(statuses) != 1 || statuses[0].To != market.StatusSuccess {
		t.Fatalf("sweep = %+v, want one move to success", statuses)
	}
}

// TestSweepLeavesALiveDealAlone: an unfinished deal is not described as cancelled or
// expired, because neither is true yet.
func TestSweepLeavesALiveDealAlone(t *testing.T) {
	const created = int64(1_700_000_000)

	records := map[string]*model.Swap{
		"0123456789ab": {SwapID: "0123456789ab", State: state.BTCFunded},
	}

	fixture := newSweepFixture(t, market.StatusInProgress, created, created+600, records)

	statuses, err := SweepListings(context.Background(), fixture.env, fixture.book(t))

	if err != nil {
		t.Fatal(err)
	}

	if len(statuses) != 0 {
		t.Fatalf("sweep = %+v, want no republish for a live deal", statuses)
	}
}

// TestSweepLeavesAnotherMakersListingAlone: only the maker can move its own slot, and
// the sweep is not an exception.
func TestSweepLeavesAnotherMakersListingAlone(t *testing.T) {
	const created = int64(1_700_000_000)

	fixture := newSweepFixture(t, market.StatusPending, created, created+4000, nil)

	stranger, err := nostr.NewKey(strings.Repeat("22", 32))

	if err != nil {
		t.Fatal(err)
	}

	fixture.env.Identity = stranger

	statuses, err := SweepListings(context.Background(), fixture.env, fixture.book(t))

	if err != nil {
		t.Fatal(err)
	}

	if len(statuses) != 0 {
		t.Fatalf("sweep = %+v, want another maker's listing untouched", statuses)
	}
}
