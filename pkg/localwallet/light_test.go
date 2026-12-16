//go:build !js

package localwallet

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"testing"

	btcblock "git.smesh.lol/nostrino/pkg/block"
	"git.smesh.lol/nostrino/pkg/chaindata"
	"git.smesh.lol/tinywallet/pkg/domain"
	"git.smesh.lol/tinywallet/pkg/tx"
	"git.smesh.lol/tinywallet/pkg/utxo"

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

// fakeTables is the wallet's table side for the light reader's recovery paths:
// the coins it may spend, the heights its watched scripts matched, and the send
// journal, without a domain, a store or a wasm module.
type fakeTables struct {
	coins   []utxo.Coin
	matches []uint32
	sends   map[string]domain.Sent
}

func (f *fakeTables) SpendableOn(string) ([]utxo.Coin, error) { return f.coins, nil }

func (f *fakeTables) Matches(string) []uint32 { return f.matches }

func (f *fakeTables) SentTx(chain, txid string) (domain.Sent, error) {
	sent, ok := f.sends[txid]

	if !ok {
		return domain.Sent{}, fmt.Errorf("%w: %s", domain.ErrNoSentTx, txid)
	}

	sent.Chain = chain

	return sent, nil
}

func (f *fakeTables) RecordSent(sent domain.Sent) error {
	if f.sends == nil {
		f.sends = map[string]domain.Sent{}
	}

	f.sends[sent.TxID] = sent

	return nil
}

// fixtureChain is the domain's chain reader for a test: a tip, one transaction
// per block (a filler block where the test does not name one), and the heights
// whose read fails.
type fixtureChain struct {
	t      *testing.T
	tip    uint32
	blocks map[uint32]*tx.Tx
	failAt map[uint32]error
}

func (c *fixtureChain) Position() (chaindata.Position, error) {
	return chaindata.Position{Tip: c.tip, Filters: c.tip}, nil
}

func (c *fixtureChain) Sync(uint32) (chaindata.Position, error) { return c.Position() }
func (c *fixtureChain) Prepare() (chaindata.Position, error)    { return c.Position() }
func (c *fixtureChain) FetchFilters(uint32, uint32) error       { return nil }
func (c *fixtureChain) Match([][]byte) ([]uint32, error)        { return nil, nil }
func (c *fixtureChain) Broadcast([]byte) error                  { return nil }

func (c *fixtureChain) Block(height uint32) ([]byte, error) {
	if err, ok := c.failAt[height]; ok {
		return nil, err
	}

	transaction, ok := c.blocks[height]

	if !ok {
		transaction = fillerTx(height)
	}

	return fixtureBlock(c.t, height, transaction), nil
}

// fillerTx pays nothing the test asks about, so a block that is not the funding
// block still parses and verifies.
func fillerTx(height uint32) *tx.Tx {
	transaction := tx.New()
	transaction.AddInput(tx.Outpoint{Hash: [32]byte{0xfe, byte(height)}, Index: 0}, 0xffffffff)
	transaction.AddOutput(1, []byte{0x00, 0x14, 0xff, byte(height)})

	return transaction
}

// fixtureBlock wraps one transaction in a header whose merkle root is that
// transaction's id. The height is in the time field so two fixture blocks have
// two hashes.
func fixtureBlock(t *testing.T, height uint32, transaction *tx.Tx) []byte {
	t.Helper()

	raw, err := transaction.Serialize()

	if err != nil {
		t.Fatal(err)
	}

	id, err := transaction.TxID()

	if err != nil {
		t.Fatal(err)
	}

	header := make([]byte, btcblock.HeaderLen)
	binary.LittleEndian.PutUint32(header[0:4], 1)
	binary.LittleEndian.PutUint32(header[68:72], height)
	copy(header[36:68], id[:])

	return append(append(header, 0x01), raw...)
}

// TestTxOutFindsAWatchedOutputOlderThanTheTipWindow: the fallback read is for a
// counterparty output the wallet's coin table does not hold. The wallet matched
// the watched script at the height the funding is in, so that height is where
// the read starts; a fixed window from the tip missed a funding older than it
// and left the observer with the money locked.
func TestTxOutFindsAWatchedOutputOlderThanTheTipWindow(t *testing.T) {
	const tip = 60

	funding := tx.New()
	funding.AddInput(tx.Outpoint{Hash: [32]byte{0x01}, Index: 0}, 0xffffffff)
	funding.AddOutput(50_000, []byte{0x00, 0x14, 1, 2, 3})

	txid, err := funding.TxIDHex()

	if err != nil {
		t.Fatal(err)
	}

	light := &LightChain{
		ChainName:  "btc",
		Wallet:     &fakeTables{matches: []uint32{20}},
		WalletName: "btc",
		Client: &fixtureChain{
			t:      t,
			tip:    tip,
			blocks: map[uint32]*tx.Tx{20: funding},
		},
	}

	out, err := light.TxOut(context.Background(), txid, 0)

	if err != nil {
		t.Fatalf("txout: %v", err)
	}

	if out == nil {
		t.Fatal("a funding forty blocks below the tip was reported as absent")
	}

	if want := tip - 20 + 1; out.Confirmations != int64(want) {
		t.Fatalf("confirmations = %d, want %d", out.Confirmations, want)
	}

	if got := out.Value.String(); got != "0.0005" {
		t.Fatalf("value = %s", got)
	}
}

// TestTxOutReportsABlockReadError: a block that cannot be read is not a block
// that holds no spend. The spent check used to skip the error, so the coin was
// reported unspent and the engine built a claim against a spent outpoint.
func TestTxOutReportsABlockReadError(t *testing.T) {
	coinTx := tx.New()
	coinTx.AddInput(tx.Outpoint{Hash: [32]byte{0x02}, Index: 0}, 0xffffffff)
	coinTx.AddOutput(70_000, []byte{0x00, 0x14, 9})

	id, err := coinTx.TxID()

	if err != nil {
		t.Fatal(err)
	}

	light := &LightChain{
		ChainName: "btc",
		Wallet: &fakeTables{coins: []utxo.Coin{{
			Chain: "btc", TxID: id, Vout: 0, Value: 70_000, Height: 10,
			Script: []byte{0x00, 0x14, 9},
		}}},
		WalletName: "btc",
		Client: &fixtureChain{
			t:      t,
			tip:    20,
			failAt: map[uint32]error{15: errors.New("peer is gone")},
		},
	}

	out, err := light.TxOut(context.Background(), printTxID(id), 0)

	if err == nil {
		t.Fatalf("txout = %+v after a failed block read, want an error", out)
	}

	if !strings.Contains(err.Error(), "block 15") {
		t.Fatalf("the error does not name the block: %v", err)
	}
}

// TestSendRawJournalsTheSettlement: a settlement this engine broadcast is a
// transaction the wallet sent, and recovery asks the journal for it. The height
// is not known at broadcast time, so a supplied block hash resolves it and is
// persisted for the next call.
func TestSendRawJournalsTheSettlement(t *testing.T) {
	const tip = 60

	settlement := tx.New()
	settlement.AddInput(tx.Outpoint{Hash: [32]byte{0x03}, Index: 0}, 0xffffffff)
	settlement.AddOutput(90_000, []byte{0x00, 0x14, 7, 7, 7})

	hexTx, err := settlement.Hex()

	if err != nil {
		t.Fatal(err)
	}

	txid, err := settlement.TxIDHex()

	if err != nil {
		t.Fatal(err)
	}

	tables := &fakeTables{}
	light := &LightChain{
		ChainName:  "btc",
		Wallet:     tables,
		WalletName: "btc",
		Client:     &fixtureChain{t: t, tip: tip},
	}

	hash, err := light.BlockHash(context.Background(), 30)

	if err != nil {
		t.Fatal(err)
	}

	broadcast, err := light.SendRaw(context.Background(), hexTx)

	if err != nil || broadcast != txid {
		t.Fatalf("broadcast = %q, %v", broadcast, err)
	}

	sent, err := tables.SentTx("btc", txid)

	if err != nil {
		t.Fatalf("the broadcast settlement was not journaled: %v", err)
	}

	if sent.Hex != hexTx {
		t.Fatalf("journaled hex = %q, want the bytes broadcast", sent.Hex)
	}

	// A settlement must not look like a payment: recovery matches funding on
	// address and amount, and zeroing them keeps a settlement out of that match.
	if sent.Address != "" || sent.Amount != 0 || sent.Vout != 0 {
		t.Fatalf("a settlement was journaled as a payment: %+v", sent)
	}

	got, err := light.RawTx(context.Background(), txid, hash)

	if err != nil {
		t.Fatalf("raw tx: %v", err)
	}

	if got.BlockHash != hash {
		t.Fatalf("block hash = %q, want %q", got.BlockHash, hash)
	}

	if want := int64(tip - 30 + 1); got.Confirmations != want {
		t.Fatalf("confirmations = %d, want %d", got.Confirmations, want)
	}

	updated, err := tables.SentTx("btc", txid)

	if err != nil {
		t.Fatal(err)
	}

	if updated.Height != 30 {
		t.Fatalf("the resolved height was not persisted: %+v", updated)
	}
}

// TestTxOutScansBackWithoutMatchMarkers: without a match marker there is
// nothing to narrow the search with, and the bounded backward scan is the
// fallback. Its bound is a day of blocks, not the twenty the reader used to
// read.
func TestTxOutScansBackWithoutMatchMarkers(t *testing.T) {
	const tip = 300

	funding := tx.New()
	funding.AddInput(tx.Outpoint{Hash: [32]byte{0x04}, Index: 0}, 0xffffffff)
	funding.AddOutput(40_000, []byte{0x00, 0x14, 4, 4, 4})

	txid, err := funding.TxIDHex()

	if err != nil {
		t.Fatal(err)
	}

	light := &LightChain{
		ChainName:  "btc",
		Wallet:     &fakeTables{},
		WalletName: "btc",
		Client: &fixtureChain{
			t:      t,
			tip:    tip,
			blocks: map[uint32]*tx.Tx{100: funding},
		},
	}

	out, err := light.TxOut(context.Background(), txid, 0)

	if err != nil {
		t.Fatalf("txout: %v", err)
	}

	if out == nil {
		t.Fatal("a funding two hundred blocks below the tip was reported as absent")
	}

	if want := tip - 100 + 1; out.Confirmations != int64(want) {
		t.Fatalf("confirmations = %d, want %d", out.Confirmations, want)
	}
}
