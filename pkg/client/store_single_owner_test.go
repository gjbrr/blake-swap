package client

import (
	"context"
	"errors"
	"testing"
)

// TestCreateRefusesOverALiveVault: a second create replaces the verifier and orphans
// every record under the first key, so it must not be a thing a page can do by accident.
func TestCreateRefusesOverALiveVault(t *testing.T) {
	ctx := context.Background()
	kv := NewMemory()

	if _, err := Create(ctx, kv, "one"); err != nil {
		t.Fatalf("first create = %v", err)
	}

	if _, err := Create(ctx, kv, "two"); !errors.Is(err, ErrVaultExists) {
		t.Fatalf("second create = %v, want ErrVaultExists", err)
	}
}

// TestStaleHandleRefusesToWrite: a handle that unlocked before another replaced the
// vault must fail its first write rather than seal a record nobody can open.
func TestStaleHandleRefusesToWrite(t *testing.T) {
	ctx := context.Background()
	kv := NewMemory()

	first, err := Create(ctx, kv, "one")

	if err != nil {
		t.Fatalf("create = %v", err)
	}

	if err := first.PutSecret(ctx, "identity", []byte("aa")); err != nil {
		t.Fatalf("owner write = %v", err)
	}

	// Simulate a replacement by writing a verifier this handle did not produce, which
	// is exactly what a create from another handle would leave.
	if err := kv.Put(ctx, verifierKey, []byte("a verifier from another handle")); err != nil {
		t.Fatalf("kv put = %v", err)
	}

	if err := first.PutSecret(ctx, "identity", []byte("bb")); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("stale write = %v, want ErrNotOwner", err)
	}
}

// TestForeignRecordIsNamed: a record sealed under another key is reported as foreign,
// not as corruption, because that is the case with a recovery.
func TestForeignRecordIsNamed(t *testing.T) {
	ctx := context.Background()
	kv := NewMemory()

	other := NewMemory()
	foreignStore, err := Create(ctx, other, "other")

	if err != nil {
		t.Fatalf("create = %v", err)
	}

	if err := foreignStore.PutSecret(ctx, "identity", []byte("aa")); err != nil {
		t.Fatalf("foreign write = %v", err)
	}

	foreignValue, _, err := other.Get(ctx, "secret/identity")

	if err != nil {
		t.Fatalf("read = %v", err)
	}

	if _, err := Create(ctx, kv, "mine"); err != nil {
		t.Fatalf("create = %v", err)
	}

	if err := kv.Put(ctx, "secret/identity", foreignValue); err != nil {
		t.Fatalf("kv put = %v", err)
	}

	mine, err := Open(ctx, kv, "mine")

	if err != nil {
		t.Fatalf("open = %v", err)
	}

	if _, _, err := mine.GetSecret(ctx, "identity"); !errors.Is(err, ErrForeignRecord) {
		t.Fatalf("foreign read = %v, want ErrForeignRecord", err)
	}
}

// TestMalformedRecordIsNotForeign: a record whose stored value never parsed is damaged,
// not sealed by another writer. Naming it foreign would send the operator to the wrong
// recovery and hide the record that actually needs attention.
func TestMalformedRecordIsNotForeign(t *testing.T) {
	ctx := context.Background()
	kv := NewMemory()

	if _, err := Create(ctx, kv, "mine"); err != nil {
		t.Fatalf("create = %v", err)
	}

	id := "aaaa00000005"

	if err := kv.Put(ctx, recordPrefix+id, []byte("!!!! not base64 !!!!")); err != nil {
		t.Fatalf("kv put = %v", err)
	}

	st, err := Open(ctx, kv, "mine")

	if err != nil {
		t.Fatalf("open = %v", err)
	}

	if _, err := st.Load(ctx, id); err == nil {
		t.Fatal("a malformed record loaded")
	} else if errors.Is(err, ErrForeignRecord) {
		t.Fatalf("a malformed record was reported as foreign: %v", err)
	}
}
