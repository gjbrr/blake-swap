//go:build !js

package localwallet

import (
	"context"
	"strings"
	"testing"

	"github.com/gjbrr/blake-swap/internal/rigtest"
)

// TestLightChainReadsTheDomain proves the head-worker chain surface: blocks,
// transactions and the wallet's coins come from the tinywallet domain and its
// chain client, not from node JSON-RPC.
func TestLightChainReadsTheDomain(t *testing.T) {
	rig := rigtest.Load(t)
	ctx := context.Background()

	dom, _ := headlessDomain(t)
	headlessAddChains(t, dom, rig)

	if _, err := dom.Restore("btc", "zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo wrong", "demo"); err != nil {
		t.Fatal(err)
	}

	address := headlessAddress(t, dom, "btc")
	headlessFaucet(t, rig, "btc", address, "0.01")
	headlessSync(t, dom, "btc")

	light := &LightChain{
		ChainName:  "btc",
		HRP:        "bcrt",
		Client:     regtestChain{t: t, rig: rig, chain: "btc"},
		Wallet:     dom,
		WalletName: "btc",
	}

	if light.Name() != "btc" {
		t.Fatalf("name = %s", light.Name())
	}

	tip := uint32(rig.HeightOf(t, "btc"))
	hash, err := light.BlockHash(ctx, int64(tip))

	if err != nil {
		t.Fatalf("block hash: %v", err)
	}

	block, err := light.BlockTxs(ctx, hash)

	if err != nil {
		t.Fatalf("block txs: %v", err)
	}

	if block.Hash != hash || block.Height != int64(tip) || len(block.Tx) == 0 {
		t.Fatalf("block = %+v", block)
	}

	coins, err := dom.SpendableOn("btc")

	if err != nil || len(coins) == 0 {
		t.Fatalf("coins = %d, %v", len(coins), err)
	}

	out, err := light.TxOut(ctx, printTxID(coins[0].TxID), int64(coins[0].Vout))

	if err != nil || out == nil {
		t.Fatalf("txout = %+v, %v", out, err)
	}

	if out.ScriptPubKey.Address == "" || out.Value.String() == "" {
		t.Fatalf("txout = %+v", out)
	}

	// Send through the wallet, then read the same transaction back through the
	// light reader: decode, lookup and mempool are the three head-worker reads.
	direct := NewDirect(dom)

	txid, err := direct.Send(ctx, "btc", address, 100_000, 1_000, Policy{MaxSpend: 1_000_000, MaxFee: 10_000})

	if err != nil {
		t.Fatalf("send: %v", err)
	}

	sent, err := dom.SentTx("btc", txid)

	if err != nil {
		t.Fatalf("sent: %v", err)
	}

	decoded, err := light.DecodeRaw(ctx, sent.Hex)

	if err != nil || decoded.TxID != txid {
		t.Fatalf("decode = %+v, %v", decoded, err)
	}

	raw, err := light.RawTx(ctx, txid, "")

	if err != nil || raw.TxID != txid {
		t.Fatalf("raw = %+v, %v", raw, err)
	}

	if pending, err := light.InMempool(ctx, txid); err != nil || !pending {
		t.Fatalf("in mempool = %v, %v", pending, err)
	}

	if broadcast, err := light.SendRaw(ctx, sent.Hex); err != nil || broadcast != txid {
		t.Fatalf("sendraw = %s, %v", broadcast, err)
	}

	info, err := light.MempoolInfo(ctx)

	if err != nil || info.MempoolMinFee == "" {
		t.Fatalf("mempool info = %+v, %v", info, err)
	}

	fee, err := light.EstimateSmartFee(ctx, 2)

	if err != nil || fee.Feerate == "" {
		t.Fatalf("fee = %+v, %v", fee, err)
	}

	// The node-only methods refuse by name: the local wallet builds its own
	// transactions and signs without a node PSBT.
	for _, call := range []struct {
		name string
		call func() error
	}{
		{"create raw", func() error { _, err := light.CreateRawTransaction(ctx, nil, nil); return err }},
		{"create raw at", func() error { _, err := light.CreateRawTransactionAt(ctx, nil, nil, 0); return err }},
		{"convert", func() error { _, err := light.ConvertToPSBT(ctx, "00"); return err }},
		{"utxo update", func() error { _, err := light.UtxoUpdatePSBT(ctx, "00", nil); return err }},
		{"finalize", func() error { _, err := light.FinalizePSBT(ctx, "00"); return err }},
		{"mine", func() error { _, err := light.MineToAddress(ctx, 1, address); return err }},
	} {
		err := call.call()

		if err == nil || !strings.Contains(err.Error(), "btc:") {
			t.Fatalf("%s: %v", call.name, err)
		}
	}
}

// TestSpentScanCoversTheWholeCoinLife: a coin in the table is not proof the
// outpoint is unspent, and the check used to start at tip-20, so a spend older
// than twenty blocks read as unspent. A restored record then presented a claimed
// HTLC as fundable.
func TestSpentScanCoversTheWholeCoinLife(t *testing.T) {
	from := spentScanFrom(100, 200)

	if from > 105 {
		t.Fatalf("a spend five blocks after the coin starts at %d and would be missed", from)
	}

	if from != 100 {
		t.Fatalf("scan starts at %d, want the coin's own height", from)
	}

	if got := spentScanFrom(500, 100); got != 100 {
		t.Fatalf("a coin above the tip starts at %d", got)
	}
}
