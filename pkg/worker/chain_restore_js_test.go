//go:build js && wasm

package worker

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"git.smesh.lol/nostrino/pkg/btcwire"
	"git.smesh.lol/nostrino/pkg/crypto/chainhash"
	"git.smesh.lol/nostrino/pkg/neutrino"

	"github.com/gjbrr/blake-swap/pkg/chainarchive"
	"github.com/gjbrr/blake-swap/pkg/platform"
	"github.com/gjbrr/blake-swap/pkg/proto"
)

// TestChainRestoreRefusesAnUnnamedNetwork: a crafted archive with an empty network used
// to pass the check, and the next step deleted the live store. An empty network cannot be
// shown to be this head's chain, so it is refused before any database is touched.
func TestChainRestoreRefusesAnUnnamedNetwork(t *testing.T) {
	anchor := neutrino.Anchor{
		Height:       0,
		BlockHash:    chainhash.Hash{'a'},
		FilterHeight: -1,
	}

	header := btcwire.BlockHeader{
		PrevBlock:  anchor.BlockHash,
		MerkleRoot: chainhash.Hash{1},
		Timestamp:  1,
		Bits:       1,
		Nonce:      1,
	}

	// A snapshot that Verify accepts as a chain, with its network deliberately cleared.
	snapshot := &chainarchive.Snapshot{
		Chain:   "btc",
		Anchor:  anchor,
		Headers: []chainarchive.Header{{Height: 1, Raw: header.SerializeAll()}},
	}

	if err := snapshot.Verify(); err != nil {
		t.Fatalf("the fixture is not a chain: %v", err)
	}

	var encoded bytes.Buffer

	if err := snapshot.Encode(&encoded); err != nil {
		t.Fatal(err)
	}

	data := base64.StdEncoding.EncodeToString(encoded.Bytes())

	engine := newEngineDomain(NewVaultDomain(platform.NewMemoryKV(), nil), nil)
	engine.head = &headPlan{Network: "mainnet"}

	result := engine.chainRestore(context.Background(), proto.Request{
		Command: "chain.restore",
		Args:    map[string]string{"data": data},
	})

	if result.OK {
		t.Fatal("a snapshot with no network was restored")
	}

	if !strings.Contains(result.Error, "names no network") {
		t.Fatalf("refusal = %q, want a refusal that names the missing network", result.Error)
	}
}

// TestChainRestoreRefusesAHeadWithNoNetwork: the head's own network is the other half of
// the comparison, and an empty one would match an empty archive.
func TestChainRestoreRefusesAHeadWithNoNetwork(t *testing.T) {
	header := btcwire.BlockHeader{
		PrevBlock: chainhash.Hash{'a'}, MerkleRoot: chainhash.Hash{1},
		Timestamp: 1, Bits: 1, Nonce: 1,
	}

	snapshot := &chainarchive.Snapshot{
		Chain:   "btc",
		Anchor:  neutrino.Anchor{Height: 0, BlockHash: chainhash.Hash{'a'}, FilterHeight: -1},
		Headers: []chainarchive.Header{{Height: 1, Raw: header.SerializeAll()}},
	}

	if err := snapshot.Verify(); err != nil {
		t.Fatalf("the fixture is not a chain: %v", err)
	}

	var encoded bytes.Buffer

	if err := snapshot.Encode(&encoded); err != nil {
		t.Fatal(err)
	}

	engine := newEngineDomain(NewVaultDomain(platform.NewMemoryKV(), nil), nil)
	engine.head = &headPlan{}

	result := engine.chainRestore(context.Background(), proto.Request{
		Command: "chain.restore",
		Args:    map[string]string{"data": base64.StdEncoding.EncodeToString(encoded.Bytes())},
	})

	if result.OK {
		t.Fatal("a restore into a head with no network was accepted")
	}

	if !strings.Contains(result.Error, "head has no network") {
		t.Fatalf("refusal = %q, want a refusal that names the missing network", result.Error)
	}
}
