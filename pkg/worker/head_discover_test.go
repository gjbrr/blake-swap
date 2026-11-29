package worker

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/gjbrr/blake-swap/pkg/platform"
	"github.com/gjbrr/blake-swap/pkg/proto"

	"git.smesh.lol/nostrino/pkg/registry"
)

const testRelay = "wss://swaprelay.example"

// fakeGateways is the discovery seam: a fixed listing per chain, with the calls
// it received recorded so a test can assert what discovery was asked and whether
// it was asked at all.
type fakeGateways struct {
	byChain map[string][]registry.Info
	err     error
	calls   []string
}

func (f *fakeGateways) lookup(_ context.Context, relay, chain string) ([]registry.Info, error) {
	f.calls = append(f.calls, relay+"|"+chain)

	if f.err != nil {
		return nil, f.err
	}

	return f.byChain[chain], nil
}

func candidate(gateway string, tips map[string]int64, updated int64) registry.Info {
	return registry.Info{
		Gateway:   gateway,
		URI:       "nostr+chaindata://" + gateway + "?v=1",
		Chains:    []string{"btc", "blake"},
		Tips:      tips,
		UpdatedAt: updated,
	}
}

// TestDiscoverGatewaysRanksByTipThenFreshness: the gateway a wallet follows
// decides how much history it re-scans, so the highest advertised tip wins and
// freshness only breaks a tie.
func TestDiscoverGatewaysRanksByTipThenFreshness(t *testing.T) {
	fake := &fakeGateways{byChain: map[string][]registry.Info{
		"btc": {
			candidate("aaaa", map[string]int64{"btc": 100}, 900),
			candidate("bbbb", map[string]int64{"btc": 300}, 100),
			candidate("cccc", map[string]int64{"btc": 300}, 500),
		},
	}}

	ranked, err := discoverGateways(context.Background(), fake.lookup, testRelay, "btc")

	if err != nil {
		t.Fatalf("discover = %v", err)
	}

	got := []string{ranked[0].Gateway, ranked[1].Gateway, ranked[2].Gateway}

	if got[0] != "cccc" || got[1] != "bbbb" || got[2] != "aaaa" {
		t.Fatalf("order = %v, want cccc bbbb aaaa", got)
	}
}

// TestDiscoverGatewaysComparsesTheForkByName: a gateway that lists the fork as
// xbt is the same chain as one the client asks for as blake, so the per-chain
// tip must be found under either name.
func TestDiscoverGatewaysComparesTheForkByName(t *testing.T) {
	fake := &fakeGateways{byChain: map[string][]registry.Info{
		"blake": {
			candidate("aaaa", map[string]int64{"xbt": 10, "btc": 5000}, 100),
			candidate("bbbb", map[string]int64{"blake": 900, "btc": 5000}, 100),
		},
	}}

	ranked, err := discoverGateways(context.Background(), fake.lookup, testRelay, "blake")

	if err != nil {
		t.Fatalf("discover = %v", err)
	}

	if ranked[0].Gateway != "bbbb" {
		t.Fatalf("first = %s, want the gateway whose fork tip is higher (bbbb)", ranked[0].Gateway)
	}
}

// TestDiscoverGatewaysReportsAnEmptyRelay: "no gateway" is an answer, not an
// empty list the caller has to interpret.
func TestDiscoverGatewaysReportsAnEmptyRelay(t *testing.T) {
	fake := &fakeGateways{byChain: map[string][]registry.Info{}}

	if _, err := discoverGateways(context.Background(), fake.lookup, testRelay, "btc"); !errors.Is(err, ErrNoGateway) {
		t.Fatalf("err = %v, want ErrNoGateway", err)
	}
}

// TestChoosePeerShapesTheTunnelURI: the URI the head dials must name the relay
// it was found on and the chain it is for, because a gateway serving two chains
// has one URI and a tunnel that guesses a relay is a tunnel that dials a
// different one from the relay it just asked.
func TestChoosePeerShapesTheTunnelURI(t *testing.T) {
	info := registry.Info{Gateway: "abc", URI: "nostr+chaindata://abc?v=1"}

	uri, err := choosePeer(info, testRelay, "blake")

	if err != nil {
		t.Fatalf("choose = %v", err)
	}

	if !strings.Contains(uri, "relay=wss%3A%2F%2Fswaprelay.example") {
		t.Fatalf("uri = %q, want the relay it was discovered on", uri)
	}

	if !strings.Contains(uri, "chains=blake") {
		t.Fatalf("uri = %q, want the chain it is for", uri)
	}
}

// TestChoosePeerLeavesAnExplicitRelayAlone: a listing that already names its
// relay is the gateway's own statement about where it publishes, and rewriting
// it would dial a relay that gateway never advertised on.
func TestChoosePeerLeavesAnExplicitRelayAlone(t *testing.T) {
	info := registry.Info{
		Gateway: "abc",
		URI:     "nostr+chaindata://abc?relay=wss%3A%2F%2Flisted.example&v=1",
	}

	uri, err := choosePeer(info, testRelay, "btc")

	if err != nil {
		t.Fatalf("choose = %v", err)
	}

	if strings.Contains(uri, "swaprelay.example") {
		t.Fatalf("uri = %q, kept none of the listing's own relay", uri)
	}

	if !strings.Contains(uri, "chains=btc") {
		t.Fatalf("uri = %q, want the chain", uri)
	}
}

// unlockedEngine is an unlocked vault and a domain with a discovery seam.
func unlockedEngine(t *testing.T, fake *fakeGateways) *engineDomain {
	t.Helper()

	vault := NewVaultDomain(platform.NewMemoryKV(), nil)

	if result := run(t, vault, "vault.create", map[string]string{"passphrase": "passphrase"}); !result.OK {
		t.Fatalf("create = %+v", result)
	}

	domain := newEngineDomain(vault, nil)

	if fake != nil {
		domain.gateways = fake.lookup
	}

	return domain
}

// TestConfigureHeadDiscoversFromTheRelay is the deployment's own path: a seed
// and a relay, no gateway typed anywhere.
func TestConfigureHeadDiscoversFromTheRelay(t *testing.T) {
	fake := &fakeGateways{byChain: map[string][]registry.Info{
		"btc":   {candidate("aaaa", map[string]int64{"btc": 100}, 10)},
		"blake": {candidate("bbbb", map[string]int64{"blake": 200}, 10)},
	}}

	domain := unlockedEngine(t, fake)

	result := domain.Handle(context.Background(), proto.Request{
		Command: "head.configure",
		Args: map[string]string{
			"btc_phrase":   "seed words",
			"blake_phrase": "seed words",
			"relay":        testRelay,
		},
	})

	if !result.OK {
		t.Fatalf("configure = %+v", result)
	}

	if !strings.Contains(domain.head.Peers["btc"], "aaaa") ||
		!strings.Contains(domain.head.Peers["blake"], "bbbb") {
		t.Fatalf("peers = %v", domain.head.Peers)
	}

	if len(fake.calls) != 2 {
		t.Fatalf("discovery calls = %v, want one per chain", fake.calls)
	}
}

// TestConfigureHeadPinnedPeerSkipsDiscovery: a typed URI is the operator's
// statement about which back end to use, and asking the relay anyway would let
// discovery override it.
func TestConfigureHeadPinnedPeerSkipsDiscovery(t *testing.T) {
	fake := &fakeGateways{}

	domain := unlockedEngine(t, fake)

	result := domain.Handle(context.Background(), proto.Request{
		Command: "head.configure",
		Args: map[string]string{
			"btc_phrase":   "seed words",
			"blake_phrase": "seed words",
			"btc_peer":     "ws://pinned-btc",
			"blake_peer":   "ws://pinned-blake",
		},
	})

	if !result.OK {
		t.Fatalf("configure = %+v", result)
	}

	if len(fake.calls) != 0 {
		t.Fatalf("discovery was called with a pinned peer: %v", fake.calls)
	}

	if domain.head.Peers["btc"] != "ws://pinned-btc" || domain.head.Peers["blake"] != "ws://pinned-blake" {
		t.Fatalf("peers = %v", domain.head.Peers)
	}
}

// TestConfigureHeadNeedsSeedsAndARoute: the refusal names both halves, because
// "needs a peer" is no longer the whole rule.
func TestConfigureHeadNeedsSeedsAndARoute(t *testing.T) {
	domain := unlockedEngine(t, &fakeGateways{})

	result := domain.Handle(context.Background(), proto.Request{
		Command: "head.configure",
		Args: map[string]string{
			"btc_phrase":   "seed words",
			"blake_phrase": "seed words",
		},
	})

	if result.OK || !strings.Contains(result.Error, "either a relay or both btc_peer and blake_peer") {
		t.Fatalf("result = %+v", result)
	}
}

// TestChoosePeerRewritesTheChainInAGatewayListing: a gateway lists every chain it serves,
// so its URI carries "chains=blake,btc". A head dialing btc must ask for btc, not for the
// list, or the tunnel refuses the answer as the wrong chain.
func TestChoosePeerRewritesTheChainInAGatewayListing(t *testing.T) {
	info := registry.Info{
		Gateway: "abc",
		URI:     "nostr+chaindata://abc?chains=blake%2Cbtc&relay=wss%3A%2F%2Fswaprelay.example&v=1",
	}

	uri, err := choosePeer(info, testRelay, "btc")

	if err != nil {
		t.Fatalf("choose = %v", err)
	}

	if !strings.Contains(uri, "chains=btc") {
		t.Fatalf("uri = %q, want chains=btc", uri)
	}

	if strings.Contains(uri, "blake") {
		t.Fatalf("uri = %q still names the other chain", uri)
	}

	if !strings.Contains(uri, "relay=wss%3A%2F%2Fswaprelay.example") {
		t.Fatalf("uri = %q lost the relay", uri)
	}
}

// TestPeerForChainReducesASealedMultiChainURI is the stale sealed plan: it names both
// chains because that is what the field held when it was sealed, and the head dials one.
func TestPeerForChainReducesASealedMultiChainURI(t *testing.T) {
	sealed := "nostr+chaindata://8964ed8c?chains=blake%2Cbtc&relay=wss%3A%2F%2Fswaprelay.example&v=1"

	got := peerForChain(sealed, "btc")

	if !strings.Contains(got, "chains=btc") {
		t.Fatalf("peer = %q, want chains=btc", got)
	}

	if strings.Contains(got, "blake") {
		t.Fatalf("peer = %q still names the other chain", got)
	}

	if !strings.Contains(got, "relay=wss%3A%2F%2Fswaprelay.example") {
		t.Fatalf("peer = %q lost the relay", got)
	}
}

// TestPeerForChainLeavesAPlainPeerAlone: a ws:// peer has no chain declaration, and
// inventing one would change a URI the operator pinned.
func TestPeerForChainLeavesAPlainPeerAlone(t *testing.T) {
	if got := peerForChain("ws://127.0.0.1:18444/", "btc"); got != "ws://127.0.0.1:18444/" {
		t.Fatalf("peer = %q, want it unchanged", got)
	}
}
