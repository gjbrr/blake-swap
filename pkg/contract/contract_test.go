package contract

import (
	"context"
	"strings"
	"testing"

	"github.com/gjbrr/blake-swap/pkg/amount"
	"github.com/gjbrr/blake-swap/pkg/chain"
	"github.com/gjbrr/blake-swap/pkg/model"
)

// fakeNode is the three calls derivation and funding verification make.
type fakeNode struct {
	descriptor string
	addresses  []string
	out        *chain.TxOut
}

func (f *fakeNode) DescriptorInfo(context.Context, string) (*chain.DescriptorInfo, error) {
	return &chain.DescriptorInfo{Descriptor: f.descriptor}, nil
}

func (f *fakeNode) DeriveAddresses(context.Context, string) ([]string, error) {
	return f.addresses, nil
}

func (f *fakeNode) TxOut(context.Context, string, int64) (*chain.TxOut, error) {
	return f.out, nil
}

// testSwap is a pinned swap: the HTLC cannot be derived without both keys on each leg.
func testSwap(t *testing.T) *model.Swap {
	t.Helper()

	record, err := model.New(strings.NewReader(strings.Repeat("ab", 64)), model.NewParams{
		SwapID:       "aaaa00000001",
		BlakeAmount:  amount.Blake(1_000_000),
		BTCSats:      25_000,
		BlakeTimeout: 500,
		BTCTimeout:   400,
	})

	if err != nil {
		t.Fatal(err)
	}

	alice := "0279be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798"
	bob := "03c6047f9441ed7d6d3045406e95c07cd85c778e4b8cef3ca7abac09b95c709ee5"

	record.BlakeAlicePub, record.BlakeBobPub = &alice, &bob
	record.BTCAlicePub, record.BTCBobPub = &alice, &bob

	return record
}

// TestDeriveTakesTheNodesDescriptorAndAddress: the descriptor is the node's, checksum
// included, and the amount is the swap's. Deriving either locally would be a second
// opinion the node could disagree with.
func TestDeriveTakesTheNodesDescriptorAndAddress(t *testing.T) {
	swap := testSwap(t)

	node := &fakeNode{
		descriptor: "wsh(or_i(...))#abcdefgh",
		addresses:  []string{"bcrt1qhtlc"},
	}

	derived, err := Derive(context.Background(), node, swap, chain.BTC)

	if err != nil {
		t.Fatal(err)
	}

	if derived.Descriptor != node.descriptor || derived.Address != "bcrt1qhtlc" {
		t.Fatalf("derived = %+v", derived)
	}

	if derived.Amount != swap.BTCSats || derived.Chain != chain.BTC {
		t.Fatalf("amount = %d, chain = %s", derived.Amount, derived.Chain)
	}

	if derived, err := Derive(context.Background(), node, swap, chain.Blake); err != nil {
		t.Fatal(err)
	} else if derived.Amount != swap.BlakeAmountBaseUnits {
		t.Fatalf("blake amount = %d", derived.Amount)
	}
}

// TestDeriveRefusesTwoAddresses: one contract has one address; a node that derived two
// is answering a different question.
func TestDeriveRefusesTwoAddresses(t *testing.T) {
	swap := testSwap(t)

	_, err := Derive(context.Background(), &fakeNode{
		descriptor: "d", addresses: []string{"a", "b"},
	}, swap, chain.BTC)

	if err == nil || !strings.Contains(err.Error(), "want exactly one") {
		t.Fatalf("err = %v", err)
	}
}

// TestCheckFundingRefusesTheWrongAmount: a confirmed outpoint is not a confirmed HTLC.
func TestCheckFundingRefusesTheWrongAmount(t *testing.T) {
	swap := testSwap(t)

	txid := strings.Repeat("ab", 32)
	vout := int32(0)
	swap.BTCFundingTxID, swap.BTCFundingVout = &txid, &vout

	out := &chain.TxOut{
		Value:         amount.Coin(amount.Sats(20_000).Coin().String()),
		Confirmations: 2,
	}
	out.ScriptPubKey.Address = "bcrt1qhtlc"

	_, err := CheckFunding(context.Background(), &fakeNode{
		descriptor: "d", addresses: []string{"bcrt1qhtlc"}, out: out,
	}, swap, chain.BTC)

	if err == nil || !strings.Contains(err.Error(), "amount") {
		t.Fatalf("a short funding was accepted: %v", err)
	}

	out.Value = amount.Coin(amount.Sats(25_000).Coin().String())

	check, err := CheckFunding(context.Background(), &fakeNode{
		descriptor: "d", addresses: []string{"bcrt1qhtlc"}, out: out,
	}, swap, chain.BTC)

	if err != nil {
		t.Fatal(err)
	}

	if check.Amount != "25000" || check.Expected != "bcrt1qhtlc" || check.TxID != txid {
		t.Fatalf("check = %+v", check)
	}
}

// TestCheckFundingRefusesTheWrongAddress: the amount can be right and the contract
// still be somebody else's.
func TestCheckFundingRefusesTheWrongAddress(t *testing.T) {
	swap := testSwap(t)

	txid := strings.Repeat("ab", 32)
	vout := int32(0)
	swap.BTCFundingTxID, swap.BTCFundingVout = &txid, &vout

	out := &chain.TxOut{Value: amount.Coin(amount.Sats(25_000).Coin().String()), Confirmations: 2}
	out.ScriptPubKey.Address = "bcrt1qsomebodyelse"

	_, err := CheckFunding(context.Background(), &fakeNode{
		descriptor: "d", addresses: []string{"bcrt1qhtlc"}, out: out,
	}, swap, chain.BTC)

	if err == nil || !strings.Contains(err.Error(), "address") {
		t.Fatalf("a funding to another address was accepted: %v", err)
	}
}
