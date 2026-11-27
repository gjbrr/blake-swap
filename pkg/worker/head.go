package worker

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
