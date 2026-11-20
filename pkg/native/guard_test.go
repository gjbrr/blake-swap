package native

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/gjbrr/blake-swap/pkg/chain"
)

// fakeNode is one side of the guard. It is deliberately tiny: the guard only
// asks for height, unspent coins, txout, transactions and mempool membership.
type fakeNode struct {
	height int64
	// bump makes Height advance by one after the first call, which is what the
	// opposite chain does when it produces the next block.
	bump bool
	// calls counts Height calls.
	calls int64

	coins   []chain.Unspent
	txs     map[string]*chain.Tx
	outs    map[string]bool // outpoint unspent on this chain
	mempool map[string]bool
}

func newFakeNode(height int64) *fakeNode {
	return &fakeNode{
		height:  height,
		txs:     map[string]*chain.Tx{},
		outs:    map[string]bool{},
		mempool: map[string]bool{},
	}
}

func (f *fakeNode) Height(context.Context) (int64, error) {
	f.calls++

	if f.bump && f.calls > 1 {
		return f.height + 1, nil
	}

	return f.height, nil
}

func (f *fakeNode) ListUnspent(context.Context, string) ([]chain.Unspent, error) {
	return f.coins, nil
}

func (f *fakeNode) TxOut(_ context.Context, txid string, vout int64) (*chain.TxOut, error) {
	if f.outs[fmt.Sprintf("%s:%d", txid, vout)] {
		return &chain.TxOut{}, nil
	}

	return nil, nil
}

func (f *fakeNode) Tx(ctx context.Context, _, txid string) (*chain.Tx, error) {
	return f.TxByID(ctx, txid)
}

func (f *fakeNode) TxByID(_ context.Context, txid string) (*chain.Tx, error) {
	if tx, ok := f.txs[txid]; ok {
		return tx, nil
	}

	return nil, errors.New("No such mempool or blockchain transaction")
}

func (f *fakeNode) MempoolHas(_ context.Context, txid string) (bool, error) {
	return f.mempool[txid], nil
}

func tx(id string, confirmations int64, vin ...chain.Vin) *chain.Tx {
	return &chain.Tx{TxID: id, Confirmations: confirmations, Vin: vin}
}

func coinbaseTx(id string, confirmations int64) *chain.Tx {
	return tx(id, confirmations, chain.Vin{Coinbase: "00"})
}

func spend(id string, confirmations int64, parents ...string) *chain.Tx {
	vin := make([]chain.Vin, 0, len(parents))

	for _, parent := range parents {
		vin = append(vin, chain.Vin{TxID: parent, Vout: 0})
	}

	return tx(id, confirmations, vin...)
}

func held(txid string, vout int64, confirmations int64, isCoinbase bool) chain.Unspent {
	return chain.Unspent{
		TxID: txid, Vout: vout, Confirmations: confirmations,
		Spendable: true, Coinbase: isCoinbase,
	}
}

func testGuard(funding, other *fakeNode) *Guard {
	return &Guard{
		Funding: funding, Other: other, ForkHeight: 500,
		WaitTimeout: 50 * time.Millisecond, PollInterval: time.Millisecond,
	}
}

func TestPreForkCoinIsRefused(t *testing.T) {
	funding := newFakeNode(1000)
	funding.coins = []chain.Unspent{held("pre", 0, 901, true)}
	funding.txs["pre"] = coinbaseTx("pre", 901)

	err := testGuard(funding, newFakeNode(1000)).CheckWallet(context.Background(), "alice")

	if err == nil || !contains(err.Error(), "at or below") {
		t.Fatalf("err = %v", err)
	}
}

func TestPostForkCoinbaseIsNative(t *testing.T) {
	funding := newFakeNode(1000)
	funding.coins = []chain.Unspent{held("native", 0, 401, true)}
	funding.txs["native"] = coinbaseTx("native", 401)

	if err := testGuard(funding, newFakeNode(1000)).CheckWallet(context.Background(), "alice"); err != nil {
		t.Fatal(err)
	}
}

func TestCoinbaseKnownOnTheOtherChainIsRefused(t *testing.T) {
	funding := newFakeNode(1000)
	other := newFakeNode(1000)

	funding.coins = []chain.Unspent{held("native", 0, 401, true)}
	funding.txs["native"] = coinbaseTx("native", 401)
	other.mempool["native"] = true

	err := testGuard(funding, other).CheckWallet(context.Background(), "alice")

	if err == nil || !contains(err.Error(), "other chain also knows") {
		t.Fatalf("err = %v", err)
	}

	if other.calls != 1 {
		t.Fatalf("a coinbase mempool hit must not wait; Height calls = %d", other.calls)
	}
}

func TestMempoolOnTheOtherChainRefusesTheCoin(t *testing.T) {
	funding := newFakeNode(1000)
	other := newFakeNode(1000)

	// The coin's transaction is native only if the other chain cannot validate
	// it. If it is in the other mempool, it can.
	funding.coins = []chain.Unspent{held("shared", 0, 301, false)}
	funding.txs["shared"] = spend("shared", 301, "pre")
	funding.txs["pre"] = coinbaseTx("pre", 901)
	other.mempool["shared"] = true

	err := testGuard(funding, other).CheckWallet(context.Background(), "alice")

	if err == nil || !contains(err.Error(), "valid on the other chain") {
		t.Fatalf("err = %v", err)
	}

	if other.calls != 1 {
		t.Fatalf("a mempool hit must not wait for a block; Height calls = %d", other.calls)
	}
}

func TestConfirmedOnTheOtherChainRefusesTheCoin(t *testing.T) {
	funding := newFakeNode(1000)
	other := newFakeNode(1000)

	funding.coins = []chain.Unspent{held("shared", 0, 301, false)}
	funding.txs["shared"] = spend("shared", 301, "pre")
	funding.txs["pre"] = coinbaseTx("pre", 901)
	other.txs["shared"] = spend("shared", 1, "pre")

	err := testGuard(funding, other).CheckWallet(context.Background(), "alice")

	if err == nil || !contains(err.Error(), "valid on the other chain") {
		t.Fatalf("err = %v", err)
	}
}

func TestUnspentOnTheOtherChainRefusesTheCoin(t *testing.T) {
	funding := newFakeNode(1000)
	other := newFakeNode(1000)

	funding.coins = []chain.Unspent{held("shared", 0, 301, false)}
	funding.txs["shared"] = spend("shared", 301, "pre")
	funding.txs["pre"] = coinbaseTx("pre", 901)
	other.outs["shared:0"] = true

	err := testGuard(funding, other).CheckWallet(context.Background(), "alice")

	if err == nil || !contains(err.Error(), "valid on the other chain") {
		t.Fatalf("err = %v", err)
	}
}

func TestPostForkSpendOfACoinbaseIsNative(t *testing.T) {
	funding := newFakeNode(1000)
	other := newFakeNode(1000)
	other.bump = true

	funding.coins = []chain.Unspent{held("native", 0, 301, false)}
	funding.txs["native"] = spend("native", 301, "base")
	funding.txs["base"] = coinbaseTx("base", 401)

	if err := testGuard(funding, other).CheckWallet(context.Background(), "alice"); err != nil {
		t.Fatal(err)
	}
}

func TestPostForkSpendOfAPreForkCoinIsRefused(t *testing.T) {
	funding := newFakeNode(1000)
	other := newFakeNode(1000)
	other.bump = true

	funding.coins = []chain.Unspent{held("shared", 0, 301, false)}
	funding.txs["shared"] = spend("shared", 301, "pre")
	funding.txs["pre"] = coinbaseTx("pre", 901)

	err := testGuard(funding, other).CheckWallet(context.Background(), "alice")

	if err == nil || !contains(err.Error(), "not provably native") {
		t.Fatalf("err = %v", err)
	}
}

func TestMingledSpendWithOneNativeInputIsNative(t *testing.T) {
	funding := newFakeNode(1000)
	other := newFakeNode(1000)
	other.bump = true

	funding.coins = []chain.Unspent{held("mingled", 0, 301, false)}
	funding.txs["mingled"] = spend("mingled", 301, "pre", "base")
	funding.txs["pre"] = coinbaseTx("pre", 901)
	funding.txs["base"] = coinbaseTx("base", 401)
	other.outs["pre:0"] = true // the pre-fork input is shared and unspent there

	if err := testGuard(funding, other).CheckWallet(context.Background(), "alice"); err != nil {
		t.Fatal(err)
	}
}

func TestUnconfirmedCoinIsRefused(t *testing.T) {
	funding := newFakeNode(1000)
	funding.coins = []chain.Unspent{held("unconfirmed", 0, 0, false)}

	err := testGuard(funding, newFakeNode(1000)).CheckWallet(context.Background(), "alice")

	if err == nil || !contains(err.Error(), "unconfirmed") {
		t.Fatalf("err = %v", err)
	}
}

func TestMissingAncestorIsRefused(t *testing.T) {
	funding := newFakeNode(1000)
	other := newFakeNode(1000)
	other.bump = true

	funding.coins = []chain.Unspent{held("shared", 0, 301, false)}
	funding.txs["shared"] = spend("shared", 301, "missing")

	err := testGuard(funding, other).CheckWallet(context.Background(), "alice")

	if err == nil || !contains(err.Error(), "cannot fetch transaction") {
		t.Fatalf("err = %v", err)
	}
}

func TestOtherChainThatNeverAdvancesFailsClosed(t *testing.T) {
	funding := newFakeNode(1000)
	other := newFakeNode(1000) // bump false: no next block
	other.bump = false

	funding.coins = []chain.Unspent{held("shared", 0, 301, false)}
	funding.txs["shared"] = spend("shared", 301, "pre")
	funding.txs["pre"] = coinbaseTx("pre", 901)

	err := testGuard(funding, other).CheckWallet(context.Background(), "alice")

	if err == nil || !contains(err.Error(), "did not produce a block") {
		t.Fatalf("err = %v", err)
	}
}

func TestForkZeroDisablesTheGuard(t *testing.T) {
	funding := newFakeNode(1000)
	funding.coins = []chain.Unspent{held("anything", 0, 1, false)}

	guard := testGuard(funding, newFakeNode(1000))
	guard.ForkHeight = 0

	if err := guard.CheckWallet(context.Background(), "alice"); err != nil {
		t.Fatal(err)
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(s) > 0 && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}

	return -1
}
