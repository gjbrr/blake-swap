package swap

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/gjbrr/blake-swap/pkg/amount"
	"github.com/gjbrr/blake-swap/pkg/chain"
	"github.com/gjbrr/blake-swap/pkg/fund"
	"github.com/gjbrr/blake-swap/pkg/htlc"
	"github.com/gjbrr/blake-swap/pkg/state"
	"github.com/gjbrr/blake-swap/pkg/store"
)

// TestAcceptOfferRefusesALiveSwap: a retried accept must not replace a record that
// has moved past OFFERED. The save is an upsert, so accepting over one would erase
// the funding outpoints, the settlement evidence and Bob's scan anchors.
func TestAcceptOfferRefusesALiveSwap(t *testing.T) {
	ctx := context.Background()
	engine, transport := negotiationEngine(t)

	body, _ := offeredBody(t)
	maker := makeIdentity(t)

	if err := acceptAsBob(t, engine, transport, maker, body); err != nil {
		t.Fatalf("the first accept failed: %v", err)
	}

	record, err := engine.Store.Load(ctx, "0123456789ab")

	if err != nil {
		t.Fatal(err)
	}

	record.State = state.BlakeFunded

	if err := engine.Store.Save(ctx, store.Bob, record); err != nil {
		t.Fatal(err)
	}

	err = acceptAsBob(t, engine, transport, maker, body)

	if err == nil {
		t.Fatal("a second accept over a funded swap was allowed")
	}

	if !strings.Contains(err.Error(), "already at BLAKE_FUNDED") {
		t.Fatalf("error = %v", err)
	}

	persisted, err := engine.Store.Load(ctx, "0123456789ab")

	if err != nil {
		t.Fatal(err)
	}

	if persisted.State != state.BlakeFunded {
		t.Fatalf("the record regressed to %s", persisted.State)
	}
}

// TestAcceptOfferRefusesAnOfferWithoutCreatedAt: without a creation time every
// later message expiry is in the past, so the record would be saved and stranding
// at OFFERED with nothing that can advance it.
func TestAcceptOfferRefusesAnOfferWithoutCreatedAt(t *testing.T) {
	ctx := context.Background()
	engine, transport := negotiationEngine(t)

	body, _ := offeredBody(t)
	delete(body, "created_at")

	err := acceptAsBob(t, engine, transport, makeIdentity(t), body)

	if err == nil {
		t.Fatal("an offer without created_at was accepted")
	}

	if !strings.Contains(err.Error(), "created_at") {
		t.Fatalf("error = %v", err)
	}

	if _, loadErr := engine.Store.Load(ctx, "0123456789ab"); !errors.Is(loadErr, store.ErrNotFound) {
		t.Fatalf("a refused offer left a record: %v", loadErr)
	}
}

// TestNewRefusesAnExistingRecord: a caller-supplied swap id that already exists is
// somebody's record, including its secret.
func TestNewRefusesAnExistingRecord(t *testing.T) {
	ctx := context.Background()
	engine, st := newEngine(t)

	existing := newRecord(t, "aaaa00000009")

	if err := st.Save(ctx, store.Alice, existing); err != nil {
		t.Fatal(err)
	}

	_, err := engine.New(ctx, NewRequest{
		BlakeAmount: amount.Blake(1_000_000),
		BTCSats:     25_000,
		SwapID:      existing.SwapID,
		Random:      strings.NewReader(strings.Repeat("ab", 64)),
	})

	if err == nil {
		t.Fatal("New overwrote an existing record")
	}

	if !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("error = %v", err)
	}

	persisted, loadErr := st.Load(ctx, existing.SwapID)

	if loadErr != nil {
		t.Fatal(loadErr)
	}

	if persisted.SecretHex == nil || *persisted.SecretHex != *existing.SecretHex {
		t.Fatal("the existing record's secret was replaced")
	}
}

// TestClaimBTCMarginAppliesToAnUnbroadcastCandidate: a recorded claim txid is not
// proof that the preimage is public. The candidate is saved before the broadcast and
// kept when the broadcast fails, so a retry near the timelock is a first reveal.
func TestClaimBTCMarginAppliesToAnUnbroadcastCandidate(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()

	record := settlementSwap(t, st, "aaaa00000402", state.BTCFunded)

	claimID := strings.Repeat("c3", 32)
	claimHex := "00"
	record.BTCCLaimTxID = &claimID
	record.BTCCLaimHex = &claimHex

	if err := st.Save(ctx, store.Alice, record); err != nil {
		t.Fatal(err)
	}

	node := newMempoolNode()
	node.height = record.BTCTimeout - 1

	engine := NewEngine(st, fund.NewMemStore(), node, node)
	engine.Identity = aliceIdentity

	_, err := engine.ClaimBTC(ctx, record.SwapID)

	if err == nil {
		t.Fatal("a claim inside the margin was allowed because a txid was recorded")
	}

	if !strings.Contains(err.Error(), "within") {
		t.Fatalf("error = %v", err)
	}
}

// TestClaimIsPublic: only a confirmed claim or one in a mempool exempts the margin.
func TestClaimIsPublic(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()

	txid := strings.Repeat("c3", 32)
	hexTx := "00"

	cases := []struct {
		name      string
		txid      *string
		hex       *string
		blockHash *string
		mempool   bool
		want      bool
	}{
		{name: "nothing recorded", want: false},
		{name: "candidate only", txid: &txid, hex: &hexTx, want: false},
		{name: "in the mempool", txid: &txid, hex: &hexTx, mempool: true, want: true},
		{
			name: "confirmed", txid: &txid, hex: &hexTx,
			blockHash: strPtr(strings.Repeat("c4", 32)), want: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			record := settlementSwap(t, st, "aaaa00000403", state.BTCFunded)
			record.BTCCLaimTxID = tc.txid
			record.BTCCLaimHex = tc.hex
			record.BTCCLaimBlockHash = tc.blockHash

			node := newMempoolNode()

			if tc.mempool {
				node.mempool[txid] = true
			}

			engine := NewEngine(st, fund.NewMemStore(), node, node)

			got, err := engine.claimIsPublic(ctx, record, "btc", node, htlc.Claim)

			if err != nil {
				t.Fatal(err)
			}

			if got != tc.want {
				t.Fatalf("claimIsPublic = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestFundingRefusesACollapsedWindow: the windows were validated when the offer was
// accepted. If the recovery gap has collapsed since, funding spends against the
// trade the policy says must not be taken.
func TestFundingRefusesACollapsedWindow(t *testing.T) {
	ctx := context.Background()
	engine, st := newEngine(t)

	record := pinnedSwap(t, st, "aaaa00000404")

	btcWindow := int64(3 * 3600)
	blakeWindow := int64(5 * 3600)
	recovery := int64(2 * 3600)
	requiredBTC := int64(1 * 3600)

	record.BTCTimeoutWindowSeconds = &btcWindow
	record.BlakeTimeoutWindowSeconds = &blakeWindow
	record.BobRecoverySeconds = &recovery
	record.RequiredBTCWindowSeconds = &requiredBTC
	record.RequiredRecoverySeconds = &recovery

	// Bitcoin still has a full window; the BLAKE leg has almost run out, so the
	// cross-chain recovery gap is what collapsed.
	record.BTCTimeout = 1000
	record.BlakeTimeout = 820
	record.State = state.Offered

	if err := st.Save(ctx, store.Alice, record); err != nil {
		t.Fatal(err)
	}

	engine.Identity = aliceIdentity

	_, err := engine.FundBlake(ctx, record.SwapID)

	if err == nil {
		t.Fatal("funding was allowed with a collapsed recovery gap")
	}

	if !strings.Contains(err.Error(), "recovery gap") {
		t.Fatalf("error = %v", err)
	}
}

// TestResumePerformsASync: the decision table recommends sync-funding and
// sync-settlement, and resume is documented as performing whatever it recommends.
func TestResumePerformsASync(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()

	node := newMempoolNode()

	engine := NewEngine(st, fund.NewMemStore(), node, node)
	engine.Identity = aliceIdentity

	record := pinnedSwap(t, st, "aaaa00000405")

	fundContract(t, node, record, "blake")
	fundContract(t, node, record, "btc")

	result, err := engine.Resume(ctx, record.SwapID)

	if err != nil {
		t.Fatalf("resume failed on a sync recommendation: %v", err)
	}

	if !result.Performed || len(result.Recovered) == 0 {
		t.Fatalf("resume did not perform the sync: %+v", result)
	}

	if result.State != state.BTCFunded {
		t.Fatalf("state = %s", result.State)
	}
}

// TestAnnounceBlakeClaimedReportsTheBlakeTxid: each announcement names the
// transaction of its own chain, not Bitcoin's.
func TestAnnounceBlakeClaimedReportsTheBlakeTxid(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()

	record := settlementSwap(t, st, "aaaa00000406", state.BlakeClaimed)

	btcClaim := strings.Repeat("d1", 32)
	blakeClaim := strings.Repeat("d2", 32)
	blockHash := strings.Repeat("d3", 32)

	record.BTCCLaimTxID = &btcClaim
	record.BTCCLaimBlockHash = &blockHash
	record.BlakeClaimTxID = &blakeClaim
	record.BlakeClaimBlockHash = &blockHash

	if err := st.Save(ctx, store.Bob, record); err != nil {
		t.Fatal(err)
	}

	transport := newRecordingTransport()

	engine := NewEngine(st, fund.NewMemStore(), newMempoolNode(), newMempoolNode())
	engine.Identity = bobIdentity
	engine.Transport = transport
	engine.Mode = "off"

	announcement, err := engine.AnnounceBlakeClaimed(ctx, record.SwapID)

	if err != nil {
		t.Fatal(err)
	}

	if announcement.TxID != blakeClaim {
		t.Fatalf("announced txid = %s, want the BLAKE claim %s", announcement.TxID, blakeClaim)
	}
}

// TestRefundBlakeRefusesALiveBTCFund: the record can be behind the chain. Bob may
// have funded Bitcoin without the announcement arriving, and refunding BLAKE then
// returns Alice's collateral while Bob's sats sit in a contract she can claim.
func TestRefundBlakeRefusesALiveBTCFund(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()

	record := pinnedSwap(t, st, "aaaa00000407")

	node := newMempoolNode()

	blakeTx, blakeVout := fundContract(t, node, record, chain.Blake)
	btcTx, btcVout := fundContract(t, node, record, chain.BTC)

	blakeIndex := int32(blakeVout)
	btcIndex := int32(btcVout)
	blakeHash := node.txs[blakeTx].BlockHash
	btcHash := node.txs[btcTx].BlockHash

	record.State = state.BlakeFunded
	record.BlakeFundingTxID = &blakeTx
	record.BlakeFundingVout = &blakeIndex
	record.BlakeFundingBlockHash = &blakeHash
	record.BTCFundingTxID = &btcTx
	record.BTCFundingVout = &btcIndex
	record.BTCFundingBlockHash = &btcHash

	if err := st.Save(ctx, store.Alice, record); err != nil {
		t.Fatal(err)
	}

	engine := NewEngine(st, fund.NewMemStore(), node, node)
	engine.Identity = aliceIdentity

	_, err := engine.RefundBlake(ctx, record.SwapID)

	if err == nil {
		t.Fatal("refund-blake was allowed while the Bitcoin leg was funded")
	}

	if !strings.Contains(err.Error(), "Bitcoin leg is funded") {
		t.Fatalf("error = %v", err)
	}
}
