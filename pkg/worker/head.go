package worker

import (
	"git.smesh.lol/tinywallet/pkg/store"
)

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

// headPersistence is the tinywallet store's durable half.
//
// The two-head demo does not need to survive a reload: the seed is restored
// from the plan on every start. A browser that wants durability can move this
// onto the vault's KV later; the store interface is the same either way.
type headPersistence struct {
	items map[string][]byte
}

func newHeadPersistence() *headPersistence {
	return &headPersistence{items: map[string][]byte{}}
}

func (p *headPersistence) Load() (map[string][]byte, error) {
	out := make(map[string][]byte, len(p.items))

	for key, value := range p.items {
		out[key] = value
	}

	return out, nil
}

func (p *headPersistence) Write(batch []store.Op) error {
	for _, op := range batch {
		if op.Delete {
			delete(p.items, op.Key)
			continue
		}

		p.items[op.Key] = append([]byte(nil), op.Value...)
	}

	return nil
}
