package worker

import (
	"context"
	"strings"
	"testing"

	"github.com/gjbrr/blake-swap/pkg/platform"
	"github.com/gjbrr/blake-swap/pkg/proto"
)

// TestHeadRestoresFromTheSealedPlan is the reload the operator makes every session:
// the head was configured once, and a new worker must come back as a head without
// anyone pressing Connect head again. Before the restore it came back in node mode,
// and its first commands asked a static host for /rpc/.
func TestHeadRestoresFromTheSealedPlan(t *testing.T) {
	ctx := context.Background()

	kv := platform.NewMemoryKV()
	vault := NewVaultDomain(kv, nil)
	engine := newEngineDomain(vault, nil)

	if r := vault.Run(ctx, "vault.create", map[string]string{"passphrase": "p"}); !r.OK {
		t.Fatalf("create = %+v", r)
	}

	// Write the sealed plan the way configureHead does, without going through the
	// head build: a build needs a relay and a gateway, and what is under test is that
	// the plan comes back, not that a gateway answers.
	for name, value := range map[string]string{
		headSecretBTCPhrase:   "seed words one",
		headSecretBlakePhrase: "seed words one",
		headSecretBTCPeer:     "ws://sealed-btc",
		headSecretBlakePeer:   "ws://sealed-blake",
		headSecretNetwork:     "mainnet",
		headSecretHRP:         "bc",
		headSecretRelay:       "wss://swaprelay.example",
	} {
		if err := vault.writeSecret(ctx, name, value); err != nil {
			t.Fatalf("seal %s: %v", name, err)
		}
	}

	restored, err := engine.restoreHead(ctx)

	if !restored {
		t.Fatal("the sealed head was not restored")
	}

	if engine.head == nil {
		t.Fatal("restore reported success but set no plan")
	}

	if engine.head.Network != "mainnet" || engine.head.HRP != "bc" {
		t.Fatalf("plan = %+v", engine.head)
	}

	if engine.head.Peers["btc"] != "ws://sealed-btc" || engine.head.Peers["blake"] != "ws://sealed-blake" {
		t.Fatalf("peers = %v", engine.head.Peers)
	}

	// The build may fail on the host (no browser head); what must not happen is the
	// plan being discarded, because the next command retries it.
	if err != nil {
		t.Logf("build reported (expected on the host): %v", err)
	}

	if engine.head == nil {
		t.Fatal("a failed build discarded the plan")
	}
}

// TestNoSealedHeadRestoresNothing: a node-mode participant must keep working, so an
// absent plan is an answer, not an error.
func TestNoSealedHeadRestoresNothing(t *testing.T) {
	ctx := context.Background()

	vault := NewVaultDomain(platform.NewMemoryKV(), nil)
	engine := newEngineDomain(vault, nil)

	if r := vault.Run(ctx, "vault.create", map[string]string{"passphrase": "p"}); !r.OK {
		t.Fatalf("create = %+v", r)
	}

	restored, err := engine.restoreHead(ctx)

	//
	// No sealed head is a refusal with a reason, not a silent nil: the reason is
	// what the operator sees after unlock, and it is what says the next commands
	// will take the node path.
	//
	if restored {
		t.Fatalf("restore reported a head from an empty vault")
	}

	if err == nil || !strings.Contains(err.Error(), "no saved head") {
		t.Fatalf("restore = %v, want a no-saved-head refusal", err)
	}
}

// TestNodeModeNeverReturnsNilHeadForStatus pins the guard that keeps a head session
// off the node path.
func TestNodeModeNeverReturnsNilHeadForStatus(t *testing.T) {
	ctx := context.Background()

	vault := NewVaultDomain(platform.NewMemoryKV(), nil)
	engine := newEngineDomain(vault, nil)

	if r := vault.Run(ctx, "vault.create", map[string]string{"passphrase": "p"}); !r.OK {
		t.Fatalf("create = %+v", r)
	}

	// No head and no proxy: the status must fail with the node path's own message,
	// which is what a node-mode deployment wants. A head deployment never reaches it.
	result := engine.Handle(ctx, proto.Request{Command: "engine.status"})

	if result.OK {
		t.Fatalf("status without a proxy = %+v", result)
	}
}
