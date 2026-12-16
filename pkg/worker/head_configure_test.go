package worker

import (
	"context"
	"strings"
	"testing"

	"github.com/gjbrr/blake-swap/pkg/platform"
	"github.com/gjbrr/blake-swap/pkg/proto"
)

// TestConfigureRefusesAnEmptySeed: pressing Connect head with empty seed fields used to
// seal an empty plan, report success, and leave a head that failed every chain read and
// could not reveal a seed. The refusal has to name the button, because that is the only
// thing the operator can act on.
func TestConfigureRefusesAnEmptySeed(t *testing.T) {
	ctx := context.Background()

	engine := newEngineDomain(NewVaultDomain(platform.NewMemoryKV(), nil), nil)

	result := engine.configureHead(ctx, protoRequestHead(map[string]string{
		"relay":      "wss://swaprelay.example",
		"btc_peer":   "nostr+chaindata://aaa?chains=btc",
		"blake_peer": "nostr+chaindata://aaa?chains=blake",
	}))

	if result.OK {
		t.Fatalf("configure with no seeds succeeded: %s", result.Text)
	}

	if !strings.Contains(result.Error, "New seed") {
		t.Fatalf("refusal does not say what to press: %q", result.Error)
	}
}

// TestConfigureRefusesOneEmptySeed: a head with one seed is one wallet short, and the
// refusal must name the chain that is missing rather than the pair.
func TestConfigureRefusesOneEmptySeed(t *testing.T) {
	ctx := context.Background()

	engine := newEngineDomain(NewVaultDomain(platform.NewMemoryKV(), nil), nil)

	result := engine.configureHead(ctx, protoRequestHead(map[string]string{
		"relay":      "wss://swaprelay.example",
		"btc_phrase": "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about",
		"btc_peer":   "nostr+chaindata://aaa?chains=btc",
		"blake_peer": "nostr+chaindata://aaa?chains=blake",
	}))

	if result.OK {
		t.Fatalf("configure with one seed succeeded: %s", result.Text)
	}

	if !strings.Contains(result.Error, "BLAKE") {
		t.Fatalf("refusal does not name the missing chain: %q", result.Error)
	}
}

// protoRequestHead is a head.configure request with the card's fields.
func protoRequestHead(args map[string]string) proto.Request {
	return proto.Request{Command: "head.configure", Args: args}
}

// TestConfigureReportsAVaultThatDidNotSave: the plan is in memory, so the command is not
// a failure, but a locked vault means the next load finds nothing. Saying "head
// configured" alone told the operator it was saved.
func TestConfigureReportsAVaultThatDidNotSave(t *testing.T) {
	ctx := context.Background()

	// The vault domain exists but no vault was created, so every seal returns "the vault
	// is locked": the same shape as a quota failure at the first write.
	engine := newEngineDomain(NewVaultDomain(platform.NewMemoryKV(), nil), nil)

	result := engine.configureHead(ctx, protoRequestHead(map[string]string{
		"relay":        "wss://swaprelay.example",
		"btc_phrase":   "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about",
		"blake_phrase": "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about",
		"btc_peer":     "nostr+chaindata://aaa?chains=btc",
		"blake_peer":   "nostr+chaindata://aaa?chains=blake",
	}))

	if !result.OK {
		t.Fatalf("the in-memory head was refused: %+v", result)
	}

	if !strings.Contains(result.Text, "vault did not save this plan") {
		t.Fatalf("the result does not say the plan was not saved: %q", result.Text)
	}

	if !strings.Contains(result.Text, "lost on reload") {
		t.Fatalf("the result does not say what will happen on reload: %q", result.Text)
	}
}
