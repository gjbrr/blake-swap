package fund

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/gjbrr/blake-swap/pkg/chain"
	"github.com/gjbrr/blake-swap/pkg/kv"
)

// intentSnapshotKey is the document a durable intent store keeps.
const intentSnapshotKey = "intents"

// DurableStore is a MemStore written through to a kv.
//
// An intent is the "money may have moved" marker written before a broadcast, so
// it has to outlive the tab: a browser that forgets it after a funding
// transaction is exactly the case the intent exists to make recoverable.
type DurableStore struct {
	*MemStore

	kv kv.Store
	mu sync.Mutex
}

// OpenDurableStore loads the intents held in kv.
func OpenDurableStore(store kv.Store) (*DurableStore, error) {
	if err := kv.Check(store); err != nil {
		return nil, err
	}

	memory := NewMemStore()
	items, err := store.Load()

	if err != nil {
		return nil, fmt.Errorf("fund: loading the intents: %w", err)
	}

	if raw, ok := items[intentSnapshotKey]; ok && len(raw) > 0 {
		var saved map[string][]byte

		if err := json.Unmarshal(raw, &saved); err != nil {
			return nil, fmt.Errorf("fund: reading the durable intents: %w", err)
		}

		for key, value := range saved {
			memory.items[key] = append([]byte(nil), value...)
		}
	}

	return &DurableStore{MemStore: memory, kv: store}, nil
}

// flush writes every intent. The caller holds d.mu.
func (d *DurableStore) flush() error {
	d.MemStore.mu.Lock()
	saved := make(map[string][]byte, len(d.MemStore.items))

	for key, value := range d.MemStore.items {
		saved[key] = append([]byte(nil), value...)
	}

	d.MemStore.mu.Unlock()

	raw, err := json.Marshal(saved)

	if err != nil {
		return err
	}

	return d.kv.Write([]kv.Op{{Key: intentSnapshotKey, Value: raw}})
}

// Write implements Store and writes the intent through.
func (d *DurableStore) Write(ctx context.Context, swapID string, ch chain.Chain, data []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if err := d.MemStore.Write(ctx, swapID, ch, data); err != nil {
		return err
	}

	return d.flush()
}

// Delete implements Store and removes the intent durably.
func (d *DurableStore) Delete(ctx context.Context, swapID string, ch chain.Chain) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if err := d.MemStore.Delete(ctx, swapID, ch); err != nil {
		return err
	}

	return d.flush()
}
