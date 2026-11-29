//go:build js && wasm

package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"git.smesh.lol/nostrino/pkg/idbstore"
	"git.smesh.lol/tinywallet/pkg/store"

	"github.com/gjbrr/blake-swap/pkg/kv"
)

// indexedKV adapts the wallet's IndexedDB persistence into the engine's kv.
//
// One database per concern, not one per key: the wallet's documents, the swap
// records and the funding intents are written by different code at different
// times, and sharing a database would make one store's Load read the others'
// documents for no reason.
type indexedKV struct {
	db *store.IndexedDB
}

// openIndexedKV opens one database by name.
func openIndexedKV(name string) (kv.Store, error) {
	db, err := store.OpenIndexedDB(name)

	if err != nil {
		return nil, fmt.Errorf("indexeddb %q: %w", name, err)
	}

	return indexedKV{db: db}, nil
}

// Load implements kv.Store.
func (i indexedKV) Load() (map[string][]byte, error) {
	return i.db.Load()
}

// Write implements kv.Store.
func (i indexedKV) Write(batch []kv.Op) error {
	ops := make([]store.Op, 0, len(batch))

	for _, op := range batch {
		ops = append(ops, store.Op{Key: op.Key, Value: op.Value, Delete: op.Delete})
	}

	return i.db.Write(ops)
}

// openHeadWalletStore opens the wallet's own durable state.
//
// The database is named after the seed pair, not after the origin: a browser
// that is given a different seed must not inherit the first wallet's coins, and
// the same seed must find its own coins again after a reload. The tag is a hash
// of the phrases, so the name discloses nothing about them.
func openHeadWalletStore(plan *headPlan) (*store.Cache, error) {
	persist, err := store.OpenIndexedDB(headWalletDBName(plan))

	if err != nil {
		return nil, fmt.Errorf("head wallet store: %w", err)
	}

	return store.Open(persist)
}

// headSeedTag names one wallet's database.
// headWalletDBName is the IndexedDB database holding one head's wallet state.
func headWalletDBName(plan *headPlan) string {
	return "tinywallet-head-" + headSeedTag(plan)
}

func headSeedTag(plan *headPlan) string {
	sum := sha256.Sum256([]byte(
		plan.Network + "\x00" + plan.Phrases["btc"] + "\x00" + plan.Phrases["blake"],
	))

	return hex.EncodeToString(sum[:8])
}

// deleteHeadWalletStore removes one head's wallet database.
func deleteHeadWalletStore(plan *headPlan) error {
	return idbstore.Delete(context.Background(), headWalletDBName(plan))
}
