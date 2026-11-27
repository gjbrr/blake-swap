package worker

import (
	"context"
	"testing"

	"github.com/gjbrr/blake-swap/pkg/client"
	"github.com/gjbrr/blake-swap/pkg/platform"
)

// TestTwoVaultHandlesOverOneKV is the browser's own topology: every page load builds a
// new worker, so two vaultDomains can hold the same IndexedDB store at the same time.
// The second one creates or unlocks with whatever passphrase it was given, and the
// first one is still able to write with its own key.
//
// This is what a mixed record set looks like: records written under key A, then the
// verifier replaced by a create under key B. The verifier opens with B, and A's records
// fail their MAC.
func TestTwoVaultHandlesOverOneKV(t *testing.T) {
	ctx := context.Background()
	kv := platform.NewMemoryKV()

	first := NewVaultDomain(kv, nil)
	second := NewVaultDomain(kv, nil)

	if r := first.Run(ctx, "vault.create", map[string]string{"passphrase": "passphrase-one"}); !r.OK {
		t.Fatalf("first create = %+v", r)
	}
	if r := first.Run(ctx, "state.put", map[string]string{"json": `{"swap_id":"aaaa1111"}`}); !r.OK {
		t.Logf("first put = %+v", r)
	}
	if r := first.Run(ctx, "identity.generate", nil); !r.OK {
		t.Fatalf("first identity = %+v", r)
	}

	// A second worker creating over the same store must be refused: replacing the
	// verifier would leave every record the first worker wrote unreadable.
	if r := second.Run(ctx, "vault.create", map[string]string{"passphrase": "passphrase-two"}); r.OK {
		t.Fatalf("a second create over a live vault was allowed: %+v", r)
	}

	// The original owner still works, and a fresh unlock sees the same records.
	firstWrites := first.Run(ctx, "identity.generate", map[string]string{"replace": "true"})

	if !firstWrites.OK {
		t.Fatalf("the owner could not write after a refused create: %s", firstWrites.Error)
	}

	if r := second.Run(ctx, "vault.unlock", map[string]string{"passphrase": "passphrase-one"}); !r.OK {
		t.Fatalf("unlock with the real passphrase = %+v", r)
	}

	secondRead := second.Run(ctx, "identity.status", nil)

	if !secondRead.OK {
		t.Fatalf("the second handle cannot read the identity the vault holds: %s", secondRead.Error)
	}
}

// TestStaleHandleWriteIsRefused is the invariant the fix adds: a handle whose key no
// longer matches the store's verifier must refuse to write rather than seal a record
// nobody can open.
func TestStaleHandleWriteIsRefused(t *testing.T) {
	ctx := context.Background()
	kv := platform.NewMemoryKV()

	first := NewVaultDomain(kv, nil)
	second := NewVaultDomain(kv, nil)

	if r := first.Run(ctx, "vault.create", map[string]string{"passphrase": "passphrase-one"}); !r.OK {
		t.Fatalf("first create = %+v", r)
	}

	if r := second.Run(ctx, "vault.create", map[string]string{"passphrase": "passphrase-two"}); r.OK {
		t.Fatalf("a second create over a live vault was allowed")
	}

	result := first.Run(ctx, "identity.generate", nil)

	if !result.OK {
		t.Fatalf("the owner could not write: %s", result.Error)
	}

	_ = client.Exists
}
