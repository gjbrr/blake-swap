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
	// a direct ws:// WebSocket peer.
	Peers map[string]string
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

	if d.headCloser != nil {
		_ = d.headCloser.Close()
		d.headCloser = nil
	}

	d.head = nil
	d.headEngine = nil
	d.headDomain = nil
}
