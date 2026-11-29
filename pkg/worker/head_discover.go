package worker

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/gjbrr/blake-swap/pkg/proto"

	"git.smesh.lol/nostrino/pkg/registry"
)

// discoverCollect is how long a discovery holds the subscription open. A
// gateway republishes its presence every five minutes, so the relay already
// holds the event; this is the round trip plus EOSE, not a wait for a new
// announcement.
const discoverCollect = 3 * time.Second

// ErrNoGateway is a relay that answered without a gateway for the chain.
var ErrNoGateway = errors.New("worker: the relay lists no gateway for this chain")

// discoverGateways asks one relay which gateways serve a chain and returns
// them best-first.
//
// The client needs only the relay: the gateway's public key is published, the
// tunnel encrypts to it, and nothing about the choice is secret. Ranking is
// tip first, because a gateway whose node is far behind makes the wallet
// re-scan history the node has already seen, then freshness, so a listing that
// has stopped being republished falls behind one that is live.
func discoverGateways(ctx context.Context, lookup func(context.Context, string, string) ([]registry.Info, error), relay, chain string) ([]registry.Info, error) {
	relay = strings.TrimSpace(relay)
	chain = strings.TrimSpace(chain)

	if relay == "" {
		return nil, errors.New("worker: discovery needs a relay URL")
	}

	if chain == "" {
		return nil, errors.New("worker: discovery needs a chain name")
	}

	found, err := lookup(ctx, relay, chain)

	if err != nil {
		return nil, err
	}

	if len(found) == 0 {
		return nil, fmt.Errorf("%w: %s on %s", ErrNoGateway, chain, relay)
	}

	ranked := append([]registry.Info{}, found...)

	sort.SliceStable(ranked, func(i, j int) bool {
		left, right := tipFor(ranked[i], chain), tipFor(ranked[j], chain)

		if left != right {
			return left > right
		}

		return ranked[i].UpdatedAt > ranked[j].UpdatedAt
	})

	return ranked, nil
}

// tipFor is a gateway's advertised tip for one chain. Info.Tip is the highest
// of the chains a multi-chain gateway serves, so a per-chain listing is the
// only number that can be compared across gateways serving different sets.
func tipFor(info registry.Info, chain string) int64 {
	for _, alias := range chainAliasesFor(chain) {
		if tip, ok := info.Tips[alias]; ok {
			return tip
		}
	}

	return info.Tip
}

// chainAliasesFor is the set of names one chain answers to, so a gateway that
// lists the fork as xbt is still comparable with a client asking for blake.
func chainAliasesFor(chain string) []string {
	switch strings.ToLower(strings.TrimSpace(chain)) {
	case "xbt", "blake":
		return []string{"xbt", "blake"}
	case "btc", "bitcoin", "mainnet":
		return []string{"btc", "bitcoin"}
	default:
		return []string{strings.ToLower(strings.TrimSpace(chain))}
	}
}

// choosePeer is the URI the head dials for one chain: the best-ranked gateway's
// own URI, with the relay it was found on made explicit. A listing that omits
// the relay leaves the tunnel to guess one, and the guess is not the relay the
// client just talked to.
func choosePeer(info registry.Info, relay, chain string) (string, error) {
	uri := strings.TrimSpace(info.URI)

	if uri == "" {
		if info.Gateway == "" {
			return "", errors.New("worker: the gateway listing names no key")
		}

		uri = "nostr+chaindata://" + info.Gateway + "?v=1"
	}

	if strings.Contains(uri, "relay=") {
		return withChain(uri, chain), nil
	}

	separator := "?"

	if strings.Contains(uri, "?") {
		separator = "&"
	}

	return withChain(uri+separator+"relay="+urlEncode(relay), chain), nil
}

// withChain makes the chain the head is dialing explicit in the URI, because a
// gateway serving two chains has one URI and the tunnel needs to know which.
func withChain(uri, chain string) string {
	//
	// The chain is rewritten, not honoured. A gateway's own listing names every chain it
	// serves ("chains=blake,btc"), and a head that dials that URI for btc asks the
	// tunnel to carry a session whose declared chain is a list. The tunnel then rejects
	// the answer as the wrong chain, which surfaces as "the gateway sent nothing" rather
	// than as a URI this code built wrong.
	//
	if at := strings.Index(uri, "chains="); at >= 0 {
		rest := uri[at+len("chains="):]
		if amp := strings.IndexByte(rest, '&'); amp >= 0 {
			return uri[:at] + "chains=" + urlEncode(chain) + rest[amp:]
		}

		return uri[:at] + "chains=" + urlEncode(chain)
	}

	separator := "?"

	if strings.Contains(uri, "?") {
		separator = "&"
	}

	return uri + separator + "chains=" + urlEncode(chain)
}

// urlEncode escapes one query value the way net/url does for a query component: the
// URI is carried as an opaque string through several layers that would each decode it, so
// it is escaped once here and nowhere else.
func urlEncode(value string) string {
	var out strings.Builder

	for i := 0; i < len(value); i++ {
		c := value[i]

		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '-', c == '_', c == '.', c == '~':
			out.WriteByte(c)
		default:
			fmt.Fprintf(&out, "%%%02X", c)
		}
	}

	return out.String()
}

// gatewayCandidate is one gateway a relay lists, as the page offers it. The
// selection is the operator's when there is more than one, so every candidate
// carries the numbers that make the choice decidable.
type gatewayCandidate struct {
	Gateway string `json:"gateway"`
	Version string `json:"version,omitempty"`
	URI     string `json:"uri"`
	Chain   string `json:"chain"`
	Tip     int64  `json:"tip"`
	Updated int64  `json:"updated_at,omitempty"`
	// Chosen marks the candidate discovery would pick on its own.
	Chosen bool `json:"chosen"`
}

// discoveryView is what head.discover answers: the relay, and per chain every
// gateway that serves it, best-first.
type discoveryView struct {
	Relay   string                        `json:"relay"`
	ByChain map[string][]gatewayCandidate `json:"by_chain"`
}

// discoverHead runs discovery for the chains the head will dial and reports
// every candidate, not only the winner.
//
// A relay with several back ends is the normal case once more than one operator
// runs a gateway, and picking one silently would hide the others and make the
// choice look like the relay's rather than the operator's. The head only uses a
// named gateway when one is asked for; otherwise it takes the first.
func (d *engineDomain) discoverHead(ctx context.Context, request proto.Request) proto.Result {
	relay := strings.TrimSpace(request.Args["relay"])

	if relay == "" {
		return failed(request.Command, fmt.Errorf("head.discover needs a relay URL"))
	}

	view := discoveryView{Relay: relay, ByChain: make(map[string][]gatewayCandidate, 2)}

	for _, chain := range []string{"btc", "blake"} {
		ranked, err := discoverGateways(ctx, d.gatewayLookup(), relay, chain)

		if err != nil {
			return failed(request.Command, err)
		}

		candidates := make([]gatewayCandidate, 0, len(ranked))

		for index, info := range ranked {
			uri, err := choosePeer(info, relay, chain)

			if err != nil {
				return failed(request.Command, err)
			}

			candidates = append(candidates, gatewayCandidate{
				Gateway: info.Gateway,
				Version: info.Version,
				URI:     uri,
				Chain:   chain,
				Tip:     tipFor(info, chain),
				Updated: info.UpdatedAt,
				Chosen:  index == 0,
			})
		}

		view.ByChain[chain] = candidates
	}

	if request.Args["json"] == "1" {
		result, err := proto.WithData(proto.Result{Command: request.Command, OK: true}, view)

		if err != nil {
			return failed(request.Command, err)
		}

		return result
	}

	var out strings.Builder

	for _, chain := range []string{"btc", "blake"} {
		fmt.Fprintf(&out, "%s:\n", chain)

		for _, candidate := range view.ByChain[chain] {
			marker := "  "

			if candidate.Chosen {
				marker = "* "
			}

			fmt.Fprintf(&out, "%s%s tip=%d %s\n", marker, candidate.Gateway, candidate.Tip, candidate.URI)
		}
	}

	return proto.Result{Command: request.Command, OK: true, Text: strings.TrimRight(out.String(), "\n")}
}

// gatewayLookup is the discovery seam, with the production default when the
// domain was built without one. A head never discovers through a Go net dialer:
// inside the browser there is no netdev, so the transport is the page's own
// WebSocket, supplied by the wasm build through registryTransport.
func (d *engineDomain) gatewayLookup() func(context.Context, string, string) ([]registry.Info, error) {
	if d.gateways != nil {
		return d.gateways
	}

	return func(ctx context.Context, relayURL, chain string) ([]registry.Info, error) {
		return registry.Discover(ctx, registryTransport(), []string{relayURL}, chain, discoverCollect)
	}
}

// peerForChain is a gateway URI with its chain declaration reduced to one chain.
//
// It runs on every dial, not only on discovery, because the URI can arrive from three
// places - discovery, a pinned field, and a plan sealed before any of this existed - and
// only the last is guaranteed to be current. Enforcing the invariant where it is needed
// is cheaper than proving every source maintains it.
func peerForChain(uri, chain string) string {
	uri = strings.TrimSpace(uri)

	if uri == "" || chain == "" {
		return uri
	}

	// A direct WebSocket peer is addressed by network address, not by a gateway
	// session: it has no chain to declare and adding one would change a URI the
	// operator pinned.
	if strings.HasPrefix(uri, "ws://") || strings.HasPrefix(uri, "wss://") {
		return uri
	}

	return withChain(uri, chain)
}
