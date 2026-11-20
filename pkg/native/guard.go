// Package native proves that a funding wallet holds only coins that are native
// to one chain, before a swap spends them.
//
// The rule is not "the coin's confirming height is above the fork". A
// transaction confirmed after the fork that spends only pre-fork coins is valid
// on both chains and can be replayed; its outputs are shared even though their
// height is above the fork. A coin is native only if its creating transaction
// is a post-fork coinbase, or spends at least one input that is itself native
// (which makes the transaction invalid on the other chain).
//
// The opposite chain's mempool is part of the proof. A transaction enters a
// node's mempool only after that node has validated it, so a transaction still
// sitting in the opposite mempool - even a low-fee one far back in the backlog -
// is valid on that chain and must disqualify the coin. If the opposite node
// cannot find the transaction and has not yet advanced past the point where it
// would have seen it, the guard waits for its next block and asks again before
// treating the absence as meaningful.
//
// The package checks the whole spendable wallet, not a chosen subset, because
// the node's sendtoaddress chooses the inputs. If any spendable coin is shared,
// funding is refused; the operator must move or coin-control it.
package native

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/gjbrr/blake-swap/pkg/chain"
)

// CoinbaseMaturity is Bitcoin's coinbase maturity. A post-fork coinbase is
// native, but it is not spendable before this many confirmations.
const CoinbaseMaturity = 100

// DefaultMaxDepth bounds the ancestry walk.
const DefaultMaxDepth = 100

// DefaultWaitTimeout bounds the wait for the opposite chain's next block.
// Bitcoin's target spacing is ten minutes; a funding command may legitimately
// wait one block, but not forever.
const DefaultWaitTimeout = 20 * time.Minute

// DefaultPollInterval is how often the opposite chain's height is read while
// waiting for its next block.
const DefaultPollInterval = 2 * time.Second

// Node is the small chain surface the guard needs.
type Node interface {
	Height(ctx context.Context) (int64, error)
	ListUnspent(ctx context.Context, wallet string) ([]chain.Unspent, error)
	TxOut(ctx context.Context, txid string, vout int64) (*chain.TxOut, error)
	// Tx returns a transaction by id, preferring the wallet's own transaction
	// store and falling back to the node's transaction index.
	Tx(ctx context.Context, wallet, txid string) (*chain.Tx, error)
	// TxByID fetches a transaction without a wallet binding. It is used on the
	// opposite chain, where this participant has no wallet.
	TxByID(ctx context.Context, txid string) (*chain.Tx, error)
	// MempoolHas reports whether a transaction is currently in this node's
	// mempool.
	MempoolHas(ctx context.Context, txid string) (bool, error)
}

// Guard checks one chain's funding wallet against the other chain.
type Guard struct {
	// Funding is the chain the wallet spends on.
	Funding Node
	// Other is the other chain.
	Other Node
	// ForkHeight is the last block the two chains share. Zero disables the
	// guard, which is correct only for a chain pair with no shared history
	// (the regtest rig).
	ForkHeight uint32
	// MaxDepth bounds the ancestry walk. Zero uses DefaultMaxDepth.
	MaxDepth int
	// WaitTimeout bounds the wait for the opposite chain's next block. Zero
	// uses DefaultWaitTimeout.
	WaitTimeout time.Duration
	// PollInterval is the wait poll period. Zero uses DefaultPollInterval.
	PollInterval time.Duration
}

// New builds a guard.
func New(funding, other Node, forkHeight uint32) *Guard {
	return &Guard{Funding: funding, Other: other, ForkHeight: forkHeight}
}

// Wrap adapts a node to the guard. The transaction lookup tries the wallet's
// own transaction first (gettransaction) and then the node's transaction index
// (getrawtransaction). Without txindex a non-wallet ancestor cannot be proved,
// and the guard fails closed.
func Wrap(node *chain.Node) Node { return chainNode{node: node} }

type chainNode struct{ node *chain.Node }

func (c chainNode) Height(ctx context.Context) (int64, error) { return c.node.Height(ctx) }

func (c chainNode) ListUnspent(ctx context.Context, wallet string) ([]chain.Unspent, error) {
	return c.node.ListUnspentFor(ctx, wallet)
}

func (c chainNode) TxOut(ctx context.Context, txid string, vout int64) (*chain.TxOut, error) {
	return c.node.TxOut(ctx, txid, vout)
}

func (c chainNode) Tx(ctx context.Context, wallet, txid string) (*chain.Tx, error) {
	if walletTx, err := c.node.WalletTxIn(ctx, wallet, txid); err == nil && walletTx.Hex != "" {
		return c.node.DecodeRaw(ctx, walletTx.Hex)
	}

	return c.node.RawTx(ctx, txid, "")
}

func (c chainNode) TxByID(ctx context.Context, txid string) (*chain.Tx, error) {
	return c.node.TxByID(ctx, txid)
}

func (c chainNode) MempoolHas(ctx context.Context, txid string) (bool, error) {
	return c.node.MempoolHas(ctx, txid)
}

// CheckWallet refuses when the wallet holds any spendable coin that is not
// provably native to the funding chain.
//
// The whole spendable set is checked because sendtoaddress chooses the inputs.
// A conservative refusal is the point: a single shared coin blocks funding
// until it is moved out of the wallet.
func (g *Guard) CheckWallet(ctx context.Context, wallet string) error {
	if g == nil || g.Funding == nil || g.Other == nil || g.ForkHeight == 0 {
		return nil
	}

	tip, err := g.Funding.Height(ctx)

	if err != nil {
		return fmt.Errorf("native: chain height: %w", err)
	}

	otherTip, err := g.Other.Height(ctx)

	if err != nil {
		return fmt.Errorf("native: opposite chain height: %w", err)
	}

	coins, err := g.Funding.ListUnspent(ctx, wallet)

	if err != nil {
		return fmt.Errorf("native: list %s: %w", wallet, err)
	}

	p := &proof{
		g: g, wallet: wallet, fundingTip: tip, otherTip: otherTip,
		maxDepth: g.MaxDepth, waitTimeout: g.WaitTimeout, pollInterval: g.PollInterval,
		txs: map[string]*chain.Tx{}, other: map[string]bool{}, native: map[string]bool{},
	}
	if p.maxDepth <= 0 {
		p.maxDepth = DefaultMaxDepth
	}
	if p.waitTimeout <= 0 {
		p.waitTimeout = DefaultWaitTimeout
	}
	if p.pollInterval <= 0 {
		p.pollInterval = DefaultPollInterval
	}

	for _, coin := range coins {
		// A non-spendable coin is not a candidate for this send.
		if !coin.Spendable {
			continue
		}

		outpoint := fmt.Sprintf("%s:%d", coin.TxID, coin.Vout)
		height := coinHeight(tip, coin.Confirmations)

		// A funding candidate must be confirmed. An unconfirmed coin could be
		// replaced or could be a transaction the opposite chain has not seen.
		if coin.Confirmations <= 0 {
			return fmt.Errorf(
				"native: %s is unconfirmed; wait for a block before funding",
				outpoint,
			)
		}

		if height > 0 && uint32(height) <= g.ForkHeight {
			return fmt.Errorf(
				"native: %s is at height %d, at or below the %d fork; it exists on both chains",
				outpoint, height, g.ForkHeight,
			)
		}

		if coin.Coinbase {
			if coin.Confirmations < CoinbaseMaturity {
				return fmt.Errorf(
					"native: %s is a coinbase with %d confirmations, below maturity %d",
					outpoint, coin.Confirmations, CoinbaseMaturity,
				)
			}

			// A post-fork coinbase is expected to exist only on this chain, but
			// a miner can put the same coinbase transaction in blocks on both
			// chains. Ask the other chain without waiting: if it knows the
			// transaction, the coin is not separate. The height check above has
			// already refused a pre-fork coinbase.
			shared, _, err := p.askOther(ctx, coin.TxID, coin.Vout)

			if err != nil {
				return fmt.Errorf("native: %s: %w", outpoint, err)
			}

			if shared {
				return fmt.Errorf(
					"native: %s is a coinbase the other chain also knows; it is not a separate UTXO",
					outpoint,
				)
			}

			continue
		}

		shared, err := p.otherShared(ctx, coin.TxID, coin.Vout)

		if err != nil {
			return fmt.Errorf("native: %s: %w", outpoint, err)
		}

		if shared {
			return fmt.Errorf(
				"native: %s is valid on the other chain (mempool, chain, or unspent output); it is not a separate UTXO",
				outpoint,
			)
		}

		ok, err := p.outpoint(ctx, coin.TxID, int64(coin.Vout), 0)

		if err != nil {
			return fmt.Errorf("native: %s: %w", outpoint, err)
		}

		if !ok {
			return fmt.Errorf(
				"native: %s is not provably native: its ancestry contains no post-fork coinbase and no chain-specific input",
				outpoint,
			)
		}
	}

	return nil
}

// proof is one wallet check's caches and wait state.
type proof struct {
	g      *Guard
	wallet string
	// fundingTip is the funding chain's height at the start.
	fundingTip int64
	// otherTip is the opposite chain's height at the start.
	otherTip int64
	// maxDepth bounds the walk.
	maxDepth int
	// waitTimeout and pollInterval bound the next-block wait.
	waitTimeout  time.Duration
	pollInterval time.Duration
	// waited records that this check already waited for the opposite chain's
	// next block. One block is enough to refresh the view for every lookup.
	waited bool
	// txs caches fetched transactions on the funding chain.
	txs map[string]*chain.Tx
	// other caches whether an outpoint is shared on the other chain. Only
	// definitive answers (found, or absent after the wait) are cached.
	other map[string]bool
	// native caches whether a transaction is native. All outputs of a
	// transaction have the same status.
	native map[string]bool
}

// outpoint reports whether the transaction that created the outpoint is native
// to the funding chain.
func (p *proof) outpoint(ctx context.Context, txid string, vout int64, depth int) (bool, error) {
	if cached, ok := p.native[txid]; ok {
		return cached, nil
	}

	if depth > p.maxDepth {
		return false, fmt.Errorf("ancestry exceeds %d transactions", p.maxDepth)
	}

	tx, err := p.transaction(ctx, txid)

	if err != nil {
		return false, err
	}

	if isCoinbase(tx) {
		height := txHeight(p.fundingTip, tx.Confirmations)
		native := height > 0 && uint32(height) > p.g.ForkHeight
		p.native[txid] = native

		return native, nil
	}

	if tx.Confirmations <= 0 {
		return false, fmt.Errorf(
			"transaction %s is unconfirmed; an ancestor of a confirmed coin cannot be proven native from the mempool",
			txid,
		)
	}

	if len(tx.Vin) == 0 {
		return false, fmt.Errorf("transaction %s has no inputs", txid)
	}

	for _, input := range tx.Vin {
		if input.TxID == "" {
			continue
		}

		// The input's own transaction must be fetched for its height, and its
		// presence on the other chain is checked first. If the input's
		// transaction is valid there, the input is shared and cannot make this
		// transaction native.
		if _, err := p.transaction(ctx, input.TxID); err != nil {
			return false, err
		}

		shared, err := p.otherShared(ctx, input.TxID, input.Vout)

		if err != nil {
			return false, err
		}

		if shared {
			continue
		}

		ok, err := p.outpoint(ctx, input.TxID, input.Vout, depth+1)

		if err != nil {
			return false, err
		}

		if ok {
			p.native[txid] = true

			return true, nil
		}
	}

	p.native[txid] = false

	return false, nil
}

// otherShared reports whether a transaction (or its output) is valid on the
// opposite chain.
//
// A positive answer is immediate: the transaction is in the opposite mempool,
// confirmed there, or its output is unspent there. A negative answer waits once
// for the opposite chain's next block, then asks again; only then is the absence
// treated as meaningful.
func (p *proof) otherShared(ctx context.Context, txid string, vout int64) (bool, error) {
	key := fmt.Sprintf("%s:%d", txid, vout)
	if cached, ok := p.other[key]; ok {
		return cached, nil
	}

	shared, found, err := p.askOther(ctx, txid, vout)

	if err != nil {
		return false, err
	}

	if found {
		p.other[key] = shared

		return shared, nil
	}

	// The opposite chain did not find it. If it has not advanced past the
	// start of this check, wait for its next block and ask again. One wait is
	// enough to refresh every lookup in this check.
	if !p.waited {
		p.waited = true

		if err := p.waitNextBlock(ctx); err != nil {
			return false, err
		}

		shared, found, err = p.askOther(ctx, txid, vout)

		if err != nil {
			return false, err
		}

		if found {
			p.other[key] = shared

			return shared, nil
		}
	}

	p.other[key] = false

	return false, nil
}

// askOther asks the opposite chain three questions: is the transaction in the
// mempool, is it confirmed, and is the outpoint unspent? It returns shared and
// whether any answer was definitive (found).
func (p *proof) askOther(ctx context.Context, txid string, vout int64) (shared, found bool, err error) {
	inMempool, err := p.g.Other.MempoolHas(ctx, txid)

	if err != nil {
		return false, false, fmt.Errorf("opposite mempool %s: %w", txid, err)
	}

	if inMempool {
		return true, true, nil
	}

	out, err := p.g.Other.TxOut(ctx, txid, vout)

	if err != nil {
		return false, false, fmt.Errorf("opposite gettxout %s:%d: %w", txid, vout, err)
	}

	if out != nil {
		return true, true, nil
	}

	tx, err := p.g.Other.TxByID(ctx, txid)

	if err == nil && tx != nil {
		// A confirmed transaction is valid on that chain even if this
		// particular output has since been spent.
		return true, true, nil
	}

	if err != nil && !txNotFound(err) {
		return false, false, fmt.Errorf("opposite transaction %s: %w", txid, err)
	}

	return false, false, nil
}

// waitNextBlock waits for the opposite chain's height to move past the height
// it had at the start of the check.
func (p *proof) waitNextBlock(ctx context.Context) error {
	deadline := time.Now().Add(p.waitTimeout)

	for {
		tip, err := p.g.Other.Height(ctx)

		if err != nil {
			return fmt.Errorf("opposite chain height: %w", err)
		}

		if tip > p.otherTip {
			return nil
		}

		if time.Now().After(deadline) {
			return fmt.Errorf(
				"opposite chain is at height %d and did not produce a block within %s; cannot prove the transaction is absent",
				tip, p.waitTimeout,
			)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(p.pollInterval):
		}
	}
}

// transaction fetches and caches one transaction from the funding chain.
func (p *proof) transaction(ctx context.Context, txid string) (*chain.Tx, error) {
	if tx, ok := p.txs[txid]; ok {
		return tx, nil
	}

	tx, err := p.g.Funding.Tx(ctx, p.wallet, txid)

	if err != nil {
		return nil, fmt.Errorf(
			"cannot fetch transaction %s (%v); enable txindex or use a wallet that records its ancestry",
			txid, err,
		)
	}

	if tx.TxID == "" {
		tx.TxID = txid
	}

	if p.txs == nil {
		p.txs = map[string]*chain.Tx{}
	}

	p.txs[txid] = tx

	return tx, nil
}

func txNotFound(err error) bool {
	if err == nil {
		return false
	}

	lower := strings.ToLower(err.Error())

	return strings.Contains(lower, "no such mempool or blockchain transaction") ||
		strings.Contains(lower, "no such transaction") ||
		strings.Contains(lower, "not found")
}

func isCoinbase(tx *chain.Tx) bool {
	return tx != nil && len(tx.Vin) == 1 && tx.Vin[0].Coinbase != ""
}

func coinHeight(tip int64, confirmations int64) int64 {
	if confirmations <= 0 || tip < confirmations {
		return 0
	}

	return tip - confirmations + 1
}

func txHeight(tip int64, confirmations int64) int64 {
	return coinHeight(tip, confirmations)
}
