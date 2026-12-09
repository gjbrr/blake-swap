package swap

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"crypto/sha256"
	"encoding/hex"

	"github.com/gjbrr/blake-swap/pkg/amount"
	"github.com/gjbrr/blake-swap/pkg/chain"
	"github.com/gjbrr/blake-swap/pkg/contract"
	"github.com/gjbrr/blake-swap/pkg/fund"
	"github.com/gjbrr/blake-swap/pkg/htlc"
	"github.com/gjbrr/blake-swap/pkg/model"
	"github.com/gjbrr/blake-swap/pkg/settle"
	"github.com/gjbrr/blake-swap/pkg/state"
	"github.com/gjbrr/blake-swap/pkg/store"
)

// mempoolNode serves exactly the reads recovery needs, and panics on anything
// else — so a test that expects "no second transaction" fails loudly if the
// command decides to build one.
type mempoolNode struct {
	Node

	height  int64
	mempool map[string]bool
	txs     map[string]*chain.Tx
	blocks  map[string]*chain.VerboseBlock
	utxos   map[string]*chain.TxOut

	// walletEntries and walletTxs are what any bound wallet reports.
	walletEntries []chain.WalletEntry
	walletTxs     map[string]*chain.WalletTx

	// sendErr makes the broadcast fail, which is the case the durable candidate
	// has to survive; sent records what was offered to the node.
	sendErr error
	sent    []string
}

func newMempoolNode() *mempoolNode {
	return &mempoolNode{
		Node:      nil,
		height:    100,
		mempool:   map[string]bool{},
		txs:       map[string]*chain.Tx{},
		blocks:    map[string]*chain.VerboseBlock{},
		utxos:     map[string]*chain.TxOut{},
		walletTxs: map[string]*chain.WalletTx{},
	}
}

func (m *mempoolNode) Height(context.Context) (int64, error) { return m.height, nil }

// Bind answers with a wallet that can see the HTLC, which is all the recovery plan
// asks about.
func (m *mempoolNode) Bind(name string) chain.Wallet {
	if m.walletEntries == nil {
		m.walletEntries = nil
	}

	if m.walletTxs == nil {
		m.walletTxs = map[string]*chain.WalletTx{}
	}

	return &stubWallet{name: name, node: m}
}

// ListWallets reports the two participants.
func (m *mempoolNode) ListWallets(context.Context) ([]string, error) {
	return []string{"alice", "bob"}, nil
}

// stubWallet is a wallet with no signing ability: it knows addresses and the
// transactions the node recorded, which is all the recovery paths read from it.
type stubWallet struct {
	chain.Wallet

	name string
	node *mempoolNode
}

func (w *stubWallet) Name() string { return w.name }

func (w *stubWallet) NewAddress(context.Context) (string, error) {
	return "bcrt1qdestination", nil
}

func (w *stubWallet) AddressInfo(_ context.Context, address string) (*chain.AddressInfo, error) {
	return &chain.AddressInfo{Address: address, Solvable: true}, nil
}

func (w *stubWallet) ListTransactions(context.Context, int64, int64) ([]chain.WalletEntry, error) {
	return w.node.walletEntries, nil
}

func (w *stubWallet) Decode(ctx context.Context, hexTx string) (*chain.Tx, error) {
	return w.node.DecodeRaw(ctx, hexTx)
}

func (w *stubWallet) Tx(_ context.Context, txid string) (*chain.WalletTx, error) {
	tx, ok := w.node.walletTxs[txid]

	if !ok {
		return nil, fmt.Errorf("Invalid or non-wallet transaction id")
	}

	return tx, nil
}

// SendRaw records the broadcast and either answers with its txid or the configured
// rejection.
func (m *mempoolNode) SendRaw(_ context.Context, hexTx string) (string, error) {
	m.sent = append(m.sent, hexTx)

	if m.sendErr != nil {
		return "", m.sendErr
	}

	tx, ok := m.txs[hexTx]

	if !ok {
		return "", fmt.Errorf("broadcast of a transaction the node does not know")
	}

	return tx.TxID, nil
}

func (m *mempoolNode) BlockHash(_ context.Context, height int64) (string, error) {
	return fmt.Sprintf("%064x", height), nil
}

func (m *mempoolNode) InMempool(_ context.Context, txid string) (bool, error) {
	return m.mempool[txid], nil
}

func (m *mempoolNode) RawTx(_ context.Context, txid, _ string) (*chain.Tx, error) {
	tx, ok := m.txs[txid]

	if !ok {
		return nil, fmt.Errorf("No such transaction")
	}

	return tx, nil
}

func (m *mempoolNode) TxOut(_ context.Context, txid string, vout int64) (*chain.TxOut, error) {
	out, ok := m.utxos[fmt.Sprintf("%s:%d", txid, vout)]

	if !ok {
		return nil, nil
	}

	return out, nil
}

func (m *mempoolNode) BlockTxs(_ context.Context, hash string) (*chain.VerboseBlock, error) {
	if block, ok := m.blocks[hash]; ok {
		return block, nil
	}

	return &chain.VerboseBlock{Hash: hash}, nil
}

func (m *mempoolNode) DescriptorInfo(_ context.Context, body string) (*chain.DescriptorInfo, error) {
	sum := sha256.Sum256([]byte(body))

	return &chain.DescriptorInfo{
		Descriptor: body + "#" + hex.EncodeToString(sum[:4]),
		Checksum:   hex.EncodeToString(sum[:4]),
		IsSolvable: true,
	}, nil
}

func (m *mempoolNode) DeriveAddresses(_ context.Context, descriptor string) ([]string, error) {
	sum := sha256.Sum256([]byte(descriptor))

	return []string{"bcrt1q" + hex.EncodeToString(sum[:10])}, nil
}

func (m *mempoolNode) DecodeRaw(_ context.Context, hexTx string) (*chain.Tx, error) {
	tx, ok := m.txs[hexTx]

	if !ok {
		return nil, fmt.Errorf("TX decode failed")
	}

	return tx, nil
}

// settlementSwap builds a stored swap that is funded on both chains.
func settlementSwap(t *testing.T, st store.Store, id string, swapState state.State) *model.Swap {
	t.Helper()

	record := pinnedSwap(t, st, id)

	blakeTxID := strings.Repeat("b1", 32)
	btcTxID := strings.Repeat("b2", 32)
	vout := int32(0)
	blockHash := strings.Repeat("c1", 32)

	record.State = swapState
	record.BlakeFundingTxID = &blakeTxID
	record.BlakeFundingVout = &vout
	record.BlakeFundingBlockHash = &blockHash
	record.BTCFundingTxID = &btcTxID
	record.BTCFundingVout = &vout
	record.BTCFundingBlockHash = &blockHash

	if err := st.Save(context.Background(), store.Alice, record); err != nil {
		t.Fatal(err)
	}

	return record
}

// amountCoin renders a base-unit amount as the node would report it.
func amountCoin(baseUnits int64) amount.Coin {
	return amount.Coin(amount.Sats(baseUnits).Coin().String())
}

// claimTx builds a transaction that spends the given HTLC with a claim witness.
func claimTx(txid, fundingTxID string, vout int64, preimage string, confirmations int64) *chain.Tx {
	return &chain.Tx{
		TxID:          txid,
		Confirmations: confirmations,
		Vin: []chain.Vin{{
			TxID:    fundingTxID,
			Vout:    vout,
			Witness: []string{preimage, "30", "01", "63"},
		}},
	}
}

// refundTx builds a transaction that spends the given HTLC with a refund witness.
func refundTx(txid, fundingTxID string, vout int64, confirmations int64) *chain.Tx {
	return &chain.Tx{
		TxID:          txid,
		Confirmations: confirmations,
		Vin: []chain.Vin{{
			TxID:    fundingTxID,
			Vout:    vout,
			Witness: []string{"30", "", "63"},
		}},
	}
}

// TestClaimBTCPendingIsAdoptedNotRebuilt is the recovery rule: a recorded
// settlement in the mempool is this participant's own work, and rebuilding it
// would race itself.
func TestClaimBTCPendingIsAdoptedNotRebuilt(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()

	node := newMempoolNode()
	engine := NewEngine(st, fund.NewMemStore(), nil, node)
	engine.Identity = aliceIdentity

	record := settlementSwap(t, st, "aaaa00000201", state.BTCFunded)

	claimID := strings.Repeat("cc", 32)

	node.mempool[claimID] = true
	node.txs[claimID] = claimTx(claimID, *record.BTCFundingTxID, 0, *record.SecretHex, 0)

	record.BTCCLaimTxID = &claimID

	if err := st.Save(ctx, store.Alice, record); err != nil {
		t.Fatal(err)
	}

	result, err := engine.ClaimBTC(ctx, record.SwapID)

	if err != nil {
		t.Fatal(err)
	}

	if !result.Pending || result.TxID != claimID {
		t.Fatalf("result = %+v", result)
	}

	// An unconfirmed settlement must not advance durable protocol state.
	persisted, _ := st.Load(ctx, record.SwapID)

	if persisted.State != state.BTCFunded {
		t.Fatalf("state = %s", persisted.State)
	}
}

// TestClaimBTCRefusesARecordedSettlementOnTheWrongBranch: a recorded claim that
// used the refund branch is a contradiction, not a recovery.
func TestClaimBTCRefusesARecordedSettlementOnTheWrongBranch(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()

	node := newMempoolNode()
	engine := NewEngine(st, fund.NewMemStore(), nil, node)
	engine.Identity = aliceIdentity

	record := settlementSwap(t, st, "aaaa00000202", state.BTCFunded)

	wrongID := strings.Repeat("dd", 32)

	node.mempool[wrongID] = true
	node.txs[wrongID] = refundTx(wrongID, *record.BTCFundingTxID, 0, 0)

	record.BTCCLaimTxID = &wrongID

	if err := st.Save(ctx, store.Alice, record); err != nil {
		t.Fatal(err)
	}

	_, err := engine.ClaimBTC(ctx, record.SwapID)

	if err == nil || !strings.Contains(err.Error(), "uses refund branch") {
		t.Fatalf("err = %v", err)
	}
}

// TestSettlementCommandsGateOnRoleAndState is the cheap half of the protocol:
// the wrong side or the wrong stage never reaches a chain.
func TestSettlementCommandsGateOnRoleAndState(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()

	node := newMempoolNode()
	engine := NewEngine(st, fund.NewMemStore(), node, node)
	engine.Identity = aliceIdentity

	record := settlementSwap(t, st, "aaaa00000203", state.Offered)

	if _, err := engine.ClaimBTC(ctx, record.SwapID); err == nil ||
		!strings.Contains(err.Error(), "requires state BTC_FUNDED") {
		t.Fatalf("err = %v", err)
	}

	// Alice may not claim BLAKE; that is Bob's side of the swap.
	record.State = state.BTCClaimed

	if err := st.Save(ctx, store.Alice, record); err != nil {
		t.Fatal(err)
	}

	if _, err := engine.ClaimBlake(ctx, record.SwapID); err == nil ||
		!strings.Contains(err.Error(), "refusing BLAKE claim as protocol alice") {
		t.Fatalf("err = %v", err)
	}

	// Bob may not refund BLAKE either.
	engine.Identity = bobIdentity

	if _, err := engine.RefundBlake(ctx, record.SwapID); err == nil ||
		!strings.Contains(err.Error(), "refusing BLAKE refund as protocol bob") {
		t.Fatalf("err = %v", err)
	}
}

// TestRefundBlakeReprovesTheBTCRefund: local BTC_REFUNDED state is not authority
// to move BLAKE, because a reorg can put the Bitcoin HTLC back.
func TestRefundBlakeReprovesTheBTCRefund(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()

	node := newMempoolNode()
	engine := NewEngine(st, fund.NewMemStore(), node, node)
	engine.Identity = aliceIdentity

	record := settlementSwap(t, st, "aaaa00000204", state.BTCRefunded)

	// No confirmed refund anywhere: the BLAKE refund must be refused.
	_, err := engine.RefundBlake(ctx, record.SwapID)

	if err == nil || !strings.Contains(err.Error(), "refusing to refund BLAKE") {
		t.Fatalf("err = %v", err)
	}

	// Now put a confirmed refund on the chain and record it.
	refundID := strings.Repeat("ee", 32)

	block := &chain.VerboseBlock{Hash: *record.BTCFundingBlockHash, Height: 100}
	refund := refundTx(refundID, *record.BTCFundingTxID, 0, 2)
	refund.BlockHash = fmt.Sprintf("%064x", 100)
	node.txs[refundID] = refund
	node.blocks[refund.BlockHash] = block

	record.BTCRefundTxID = &refundID
	record.BTCRefundBlockHash = &refund.BlockHash

	if err := st.Save(ctx, store.Alice, record); err != nil {
		t.Fatal(err)
	}

	// The re-proof now succeeds, and the command proceeds to build a BLAKE
	// refund — which this node cannot do, so the error must be about building,
	// not about the re-proof.
	_, err = engine.RefundBlake(ctx, record.SwapID)

	if err == nil {
		t.Fatal("a BLAKE refund was built by a node that cannot build one")
	}

	if strings.Contains(err.Error(), "refusing to refund BLAKE") {
		t.Fatalf("the re-proof still refused a confirmed refund: %v", err)
	}
}

// TestCompleteReprovesTheActiveClaim: a swap is complete because the chain says
// so, not because the record does.
func TestCompleteReprovesTheActiveClaim(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()

	node := newMempoolNode()
	engine := NewEngine(st, fund.NewMemStore(), node, node)
	engine.Identity = bobIdentity

	record := settlementSwap(t, st, "aaaa00000205", state.BlakeClaimed)

	if err := engine.Complete(ctx, record.SwapID); err == nil ||
		!strings.Contains(err.Error(), "refusing to complete") {
		t.Fatalf("err = %v", err)
	}

	// A confirmed claim on the BLAKE chain, matching the record.
	claimID := strings.Repeat("f1", 32)

	claim := claimTx(claimID, *record.BlakeFundingTxID, 0, *record.SecretHex, 1)
	claim.BlockHash = fmt.Sprintf("%064x", 100)

	node.txs[claimID] = claim
	node.blocks[claim.BlockHash] = &chain.VerboseBlock{
		Hash: claim.BlockHash, Height: 100, Tx: []chain.Tx{*claim},
	}

	record.BlakeClaimTxID = &claimID
	record.BlakeClaimBlockHash = &claim.BlockHash

	if err := st.Save(ctx, store.Bob, record); err != nil {
		t.Fatal(err)
	}

	if err := engine.Complete(ctx, record.SwapID); err != nil {
		t.Fatalf("a confirmed claim did not complete the swap: %v", err)
	}

	persisted, _ := st.Load(ctx, record.SwapID)

	if persisted.State != state.Complete {
		t.Fatalf("state = %s", persisted.State)
	}

	// The recorded claim must be the one the chain holds.
	other := strings.Repeat("f2", 32)
	persisted.BlakeClaimTxID = &other

	if err := st.Save(ctx, store.Bob, persisted); err != nil {
		t.Fatal(err)
	}

	if err := engine.Complete(ctx, record.SwapID); err == nil {
		t.Fatal("a completed swap accepted a claim the chain does not hold")
	}
}

// TestClaimBlakeNeedsTheRevealedSecret: Bob must claim with the preimage he read
// off Bitcoin, never with a secret he made up.
func TestClaimBlakeNeedsTheRevealedSecret(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()

	node := newMempoolNode()
	engine := NewEngine(st, fund.NewMemStore(), node, node)
	engine.Identity = bobIdentity

	record := settlementSwap(t, st, "aaaa00000206", state.BTCClaimed)

	// The funding output as the chain would report it, so that the missing
	// secret is the check that fails rather than the contract.
	contract, err := contract.Derive(ctx, node, record, chain.Blake)

	if err != nil {
		t.Fatal(err)
	}

	out := &chain.TxOut{Confirmations: 2}
	out.Value = amountCoin(record.BlakeAmountBaseUnits)
	out.ScriptPubKey.Address = contract.Address
	node.utxos[fmt.Sprintf("%s:0", *record.BlakeFundingTxID)] = out

	if _, err := engine.ClaimBlake(ctx, record.SwapID); err == nil ||
		!strings.Contains(err.Error(), "revealed secret") {
		t.Fatalf("err = %v", err)
	}
}

// TestClaimBTCRefusesWithinTheRefundMargin: claiming once the refund timelock is
// at hand publishes the preimage while the counterparty can still take the
// funding back, so the claimer can lose the whole trade. The guard lives in the
// engine because the browser worker and resume-all call it directly, and a guard
// in one command line is not a guard.
func TestClaimBTCRefusesWithinTheRefundMargin(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()

	btc := &fakeNode{height: 399}
	engine := NewEngine(st, fund.NewMemStore(), nil, btc)
	engine.Identity = aliceIdentity

	record := settlementSwap(t, st, "aaaa00000290", state.BTCFunded)
	record.BTCTimeout = 400

	if err := st.Save(ctx, store.Alice, record); err != nil {
		t.Fatal(err)
	}

	// The default margin is two blocks, so 398 and later are refused.
	if _, err := engine.ClaimBTC(ctx, record.SwapID); err == nil ||
		!strings.Contains(err.Error(), "would race a refund") {
		t.Fatalf("claim at 399 with a 400 timelock answered %v", err)
	}

	if err := engine.requireClaimMargin(ctx, chain.BTC, btc, 400); err == nil {
		t.Fatal("399 was accepted against a 400 timelock")
	}

	btc.height = 397

	if err := engine.requireClaimMargin(ctx, chain.BTC, btc, 400); err != nil {
		t.Fatalf("397 was refused against a 400 timelock: %v", err)
	}

	// The same rule binds the BLAKE leg.
	if err := engine.requireClaimMargin(ctx, chain.Blake, btc, 400); err != nil {
		t.Fatalf("397 was refused against a BLAKE timelock: %v", err)
	}

	// A caller that needs a wider margin gets one.
	engine.MinClaimBlocks = 10

	if err := engine.requireClaimMargin(ctx, chain.BTC, btc, 400); err == nil {
		t.Fatal("397 was accepted with a ten-block margin")
	}
}

// TestReceiveAcceptRefusesAfterFunding: a second acceptance that arrives after
// funding would replace the keys the funded HTLC was paid to, and neither the
// claim nor the refund would find it. The state gate refuses before the
// transport is read, so the test needs no peer.
func TestReceiveAcceptRefusesAfterFunding(t *testing.T) {
	ctx := context.Background()
	engine, st := newEngine(t)

	record := newRecord(t, "aaaa00000301")
	record.State = state.BTCFunded

	if err := st.Save(ctx, store.Alice, record); err != nil {
		t.Fatal(err)
	}

	if _, err := engine.ReceiveAccept(ctx, record.SwapID); err == nil ||
		!strings.Contains(err.Error(), "requires state OFFERED") {
		t.Fatalf("a post-funding acceptance was not refused: %v", err)
	}

	// An offered swap that already pinned Bob's keys is a contradiction too.
	offered := newRecord(t, "aaaa00000302")
	key := strings.Repeat("ab", 32)
	offered.BlakeBobPub = &key

	if err := st.Save(ctx, store.Alice, offered); err != nil {
		t.Fatal(err)
	}

	if _, err := engine.ReceiveAccept(ctx, offered.SwapID); err == nil ||
		!strings.Contains(err.Error(), "already carries Bob's contract keys") {
		t.Fatalf("an acceptance over pinned keys was not refused: %v", err)
	}
}

// TestSettlementKeepsTheCandidateWhenTheBroadcastIsRejected: the signed candidate
// is the only record of a broadcast that may be in flight. A rejected broadcast
// has to leave it in place, so the retry re-broadcasts exactly those bytes instead
// of building a second transaction over the same input, and the error says so.
func TestSettlementKeepsTheCandidateWhenTheBroadcastIsRejected(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()

	node := newMempoolNode()
	engine := NewEngine(st, fund.NewMemStore(), node, node)
	engine.Identity = aliceIdentity

	record := fundedBothLegs(t, st, node, "aaaa00000630", state.BTCFunded)

	claimID := strings.Repeat("a4", 32)
	claim := claimTx(claimID, *record.BTCFundingTxID, 0, *record.SecretHex, 0)
	claim.Vout = []chain.Vout{{
		N: 0, Value: amount.Coin(amount.Sats(24_000).Coin().String()),
	}}

	node.txs["00"] = claim
	node.sendErr = fmt.Errorf("min relay fee not met")

	build := func(string) (*settle.Plan, error) {
		return &settle.Plan{Hex: "00", Vsize: 100}, nil
	}

	_, err := engine.settleAndRecord(ctx, record, chain.BTC, htlc.Claim, build,
		func(*model.Swap) error { return nil })

	if err == nil || !strings.Contains(err.Error(), "recorded candidate") {
		t.Fatalf("err = %v", err)
	}

	persisted, err := st.Load(ctx, record.SwapID)

	if err != nil {
		t.Fatal(err)
	}

	if persisted.BTCCLaimTxID == nil || *persisted.BTCCLaimTxID != claimID {
		t.Fatalf("the candidate was not recorded: %v", persisted.BTCCLaimTxID)
	}

	// The retry sends the same bytes, and a node that accepts them is all that
	// changes.
	node.sendErr = nil

	result, err := engine.settleAndRecord(ctx, record, chain.BTC, htlc.Claim, build,
		func(*model.Swap) error { return nil })

	if err != nil {
		t.Fatal(err)
	}

	if result.TxID != claimID || !result.Pending {
		t.Fatalf("result = %+v", result)
	}

	// Every byte ever offered to the node is the same transaction: the retry did
	// not build a second one over the same input.
	if len(node.sent) < 2 {
		t.Fatalf("the retry did not broadcast: %v", node.sent)
	}

	for _, hexTx := range node.sent {
		if hexTx != "00" {
			t.Fatalf("a different transaction was built: %v", node.sent)
		}
	}
}
