package worker

import (
	"context"
	"testing"

	"github.com/gjbrr/blake-swap/pkg/platform"
)

// TestVaultThroughTheWorkerDispatch is the page's real path: handleCommand, not Run.
func TestVaultThroughTheWorkerDispatch(t *testing.T) {
	ctx := context.Background()
	kv := platform.NewMemoryKV()
	vault := NewVaultDomain(kv, nil)
	engine := newEngineDomain(vault, nil)

	run := func(cmd, body string) {
		r := handleCommand(ctx, vault, engine, nil, nil, body)
		t.Logf("%s -> ok=%v text=%q err=%q", cmd, r.OK, r.Text, r.Error)
		if !r.OK && cmd != "identity.status" {
			t.Fatalf("%s failed: %s", cmd, r.Error)
		}
	}

	run("vault.create", `{"command":"vault.create","args":{"passphrase":"p"}}`)
	run("proxy.default", `{"command":"proxy.default","args":{"url":"https://x"}}`)
	run("identity.status", `{"command":"identity.status"}`)
	run("identity.generate", `{"command":"identity.generate"}`)

	// Now the same through the real store, reading back what was written.
	if _, found, err := vault.store.GetSecret(ctx, SecretIdentity); err != nil || !found {
		t.Fatalf("identity not stored: found=%v err=%v", found, err)
	}
}
