package worker

import "fmt"

// headPlan is the in-browser head: two tinywallet seeds over two nostrino
// clients. It is set by `head.configure`; until then the engine uses the RPC
// proxy, which is the old single-node arrangement.
type headPlan struct {
	// Network is "regtest" or "mainnet".
	Network string
	// HRP is the address prefix, "bcrt" for regtest and "bc" for mainnet.
	HRP string
	// Phrases is the seed phrase per chain, "btc" and "blake".
	Phrases map[string]string
	// Peers is the nostrino peer per chain: a nostr+chaindata:// gateway URI or
	// a direct ws:// WebSocket peer. A peer is the operator's override; when it
	// is empty the relay in Relay answers which gateway serves the chain.
	Peers map[string]string
	// Fallbacks are the other gateways discovery ranked, per chain. A gateway that
	// answers the tunnel but whose node serves no compact filters cannot be used at all:
	// the handshake succeeds, the filter request is never answered, and the client waits
	// out its read timeout. Nothing in the listing says whether a node has the filter
	// index, so the only way to know is to try, and the only sensible answer to "this one
	// cannot" is the next one.
	Fallbacks map[string][]string
	// Relay is the relay discovery asks which gateways serve the two chains.
	// It is routing information, not a secret: the gateway's key is published
	// and the tunnel encrypts to it.
	Relay string
}

// closeHeadLocked closes the built head without forgetting the plan.
//
// The wallet cache is flushed first, then the chain clients, then the chain
// stores: a store closed while its client is still syncing would refuse the
// syncing client's next write, and a cache closed after its store is gone would
// lose the last flush.
func (d *engineDomain) closeHeadLocked() {
	if d.headCloser != nil {
		_ = d.headCloser.Close()
		d.headCloser = nil
	}

	for index := len(d.headShutdown) - 1; index >= 0; index-- {
		d.headShutdown[index]()
	}

	d.headShutdown = nil
	d.headStores = nil
	d.headEngine = nil
	d.headDomain = nil
}

// resetHead forgets a built head.
//
// An imported vault is a different vault: its records, seeds and identity replace
// the ones the head was built from, so the next configure has to build the head
// again from the new store. Closing the wallet cache first flushes what the old
// one held.
func (d *engineDomain) resetHead() {
	d.headMu.Lock()
	defer d.headMu.Unlock()

	d.closeHeadLocked()

	d.head = nil
}

// deleteHeadWallet removes the wallet database this head's seeds derived.
//
// A vault delete destroys the seeds, so the wallet derived from them is unreachable state:
// leaving it behind means the next head with a different seed starts beside the remains of
// an older one. The plan has to be read before the vault goes, because the database name is
// a hash of the network and both phrases.
func (d *engineDomain) deleteHeadWallet() error {
	plan := d.head

	if plan == nil {
		return nil
	}

	return deleteHeadWalletStore(plan)
}

// vaultDeleted is what a vault delete leaves the engine with: no plan, no built head, and
// no wallet state derived from seeds that no longer exist.
func (d *engineDomain) vaultDeleted() {
	if err := d.deleteHeadWallet(); err != nil {
		println("head: after a vault delete: " + err.Error())
	}

	d.resetHead()
}

// chainProfileName is the nostrino profile a head follows. The profile carries
// the network parameters (genesis, magic, checkpoints), not the application's
// name for the chain, so a regtest head follows the regtest profile whichever
// side it is on. Mainnet is the one case where the two sides differ.
func chainProfileName(app, network string) string {
	if network == "" || network == "mainnet" {
		if app == "blake" {
			return "xbt"
		}

		return "btc"
	}

	return network
}

// reportProgress tells the page where a long command has got to.
//
// It lives on this side of the build tags because the automatic connect after unlock
// reports through it, and that path runs on every platform even where the head does not.
func (d *engineDomain) reportProgress(text string) {
	println("head: " + text)

	if d.progress != nil {
		d.progress(text)
	}
}

// filterLagTolerance is how far a filter index may trail its header chain and still be
// considered healthy.
//
// Core builds the index after the headers advance, so a lag of a few blocks is the normal
// state of a node at the tip. A hundred and forty-four blocks is roughly a day: beyond that
// the back end is not catching up, and a wallet scanned against it would silently miss coins.
const filterLagTolerance = 144

// checkFilterCoverage refuses a back end whose filter index is far behind its headers.
//
// The distinction this draws is the whole point: four blocks behind is a node doing its job,
// twenty-one thousand behind is a chain whose filters cannot be fetched at all. Refusing both
// would fail a healthy gateway; accepting both would hang on a broken one.
func checkFilterCoverage(name string, tip, filters uint32) error {
	if filters == 0 || tip <= filters+filterLagTolerance {
		return nil
	}

	return fmt.Errorf(
		"head %s: the gateway serves headers to %d but filters only to %d (%d behind), "+
			"so this wallet cannot be scanned; another gateway or a caught-up back end is needed",
		name, tip, filters, tip-filters)
}

// scanStart is the height a wallet's filter scan begins at.
//
// A first build starts at the tip, because a new wallet has no history of its own. It must
// never start above the filters that exist: a scan whose first block has no filter waits for
// an answer that is not there, which is the hang this clamp removes.
func scanStart(tip, filters uint32) uint32 {
	if filters > 0 && filters < tip {
		return filters
	}

	return tip
}
