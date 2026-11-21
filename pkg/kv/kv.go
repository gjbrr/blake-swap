// Package kv is the small durable map the browser head keeps its local state in.
//
// It is deliberately below the protocol: the engine's records and the funding
// intents both need "load what is there, write this batch atomically" and
// nothing else. Native builds satisfy it from a file or memory; the browser
// satisfies it from IndexedDB, where the write blocks until the transaction
// commits, so a returned error means nothing was written.
package kv

import "fmt"

// Op is one durable change: a value to store, or a key to remove.
type Op struct {
	// Key is the document name.
	Key string
	// Value is the new value. Ignored when Delete is set.
	Value []byte
	// Delete marks a removal.
	Delete bool
}

// Store is an asynchronous durable map.
//
// Load returns every key and value. Write must apply the whole batch or none
// of it: a half-applied snapshot would be an engine whose records and whose
// view of them disagree.
type Store interface {
	Load() (map[string][]byte, error)
	Write(batch []Op) error
}

// Check rejects a store that cannot be written to.
func Check(store Store) error {
	if store == nil {
		return fmt.Errorf("kv: a store is required")
	}

	return nil
}
