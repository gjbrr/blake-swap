package worker

import (
	"context"
	"strings"
	"testing"

	"github.com/gjbrr/blake-swap/pkg/platform"
)

// TestVaultDeleteNeedsConfirmation: a delete destroys the identity, the settings and the
// head's seeds, so a request that does not carry the word is refused. Without this a
// replayed or stray command wipes a vault, and the UI guard alone would not stop it.
func TestVaultDeleteNeedsConfirmation(t *testing.T) {
	ctx := context.Background()

	vault := NewVaultDomain(platform.NewMemoryKV(), nil)

	if r := vault.Run(ctx, "vault.create", map[string]string{"passphrase": "p"}); !r.OK {
		t.Fatalf("create = %+v", r)
	}

	refused := vault.Run(ctx, "vault.reset", nil)

	if refused.OK {
		t.Fatalf("delete without confirmation succeeded: %s", refused.Text)
	}

	if !strings.Contains(refused.Error, "confirm") {
		t.Fatalf("refusal does not name the confirmation: %q", refused.Error)
	}

	// The refused delete must leave the vault usable.
	if r := vault.Run(ctx, "identity.status", nil); !r.OK {
		t.Fatalf("the vault was damaged by a refused delete: %+v", r)
	}

	done := vault.Run(ctx, "vault.reset", map[string]string{"confirm": "delete"})

	if !done.OK {
		t.Fatalf("confirmed delete refused: %+v", done)
	}

	if !strings.Contains(done.Text, "deleted") {
		t.Fatalf("delete report = %q", done.Text)
	}
}
