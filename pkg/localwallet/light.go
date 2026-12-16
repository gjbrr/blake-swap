package localwallet

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	btcblock "git.smesh.lol/nostrino/pkg/block"
	"git.smesh.lol/tinywallet/pkg/bech32"
	"git.smesh.lol/tinywallet/pkg/domain"
	"git.smesh.lol/tinywallet/pkg/tx"
	"git.smesh.lol/tinywallet/pkg/utxo"

	"github.com/gjbrr/blake-swap/pkg/amount"
	"github.com/gjbrr/blake-swap/pkg/chain"
	"github.com/gjbrr/blake-swap/pkg/decimal"
)

// Tables is the part of the wallet's store the light reader reads: the coins it
// may spend, the heights its watched scripts matched, and the journal of what it
// sent. It is an interface so the reader's recovery paths can be tested without a
// browser or a wasm module.
type Tables interface {
	// SentTx reads one transaction the wallet broadcast.
	SentTx(chain, txid string) (domain.Sent, error)
	// SpendableOn lists one chain's spendable coins.
	SpendableOn(chain string) ([]utxo.Coin, error)
	// Matches lists the heights whose blocks mention the wallet's scripts.
	Matches(chain string) []uint32
	// RecordSent journals a transaction the wallet broadcast.
	RecordSent(sent domain.Sent) error
}

// LightChain is the localwallet.Chain backed by the tinywallet domain and its
// chain client. It is what the head worker uses so the swap engine never opens
// JSON-RPC inside wasm.
//
// Blocks come from the nostrino channel's verified reader. The wallet's coins
// and sent transactions come from the domain's tables. The node-only methods
// (raw transaction construction and PSBT handling) are refused: the local
// wallet signs its own spends through LocalSpend.
type LightChain struct {
	// ChainName is "btc" or "blake".
	ChainName string
	// HRP is the bech32 prefix of the chain ("bc", "bcrt", ...).
	HRP string
	// Client is the domain's chain reader.
	Client domain.Chain
	// Wallet is the tinywallet domain holding the UTXO, match and send tables.
	Wallet Tables
	// WalletName selects the chain inside the domain.
	WalletName string
	// FeeRate is the fixed sat/vB estimate. A zero value means 1 sat/vB.
	FeeRate decimal.Dec

	mu     sync.Mutex
	blocks map[uint32]*btcblock.Block
	byHash map[string]*btcblock.Block
}

var _ Chain = (*LightChain)(nil)

func (l *LightChain) Name() string { return l.ChainName }

// Height is the chain client's tip, not the wallet's last synced position.
func (l *LightChain) Height(context.Context) (int64, error) {
	position, err := l.Client.Position()

	if err != nil {
		return 0, err
	}

	return int64(position.Tip), nil
}

func (l *LightChain) block(height uint32) (*btcblock.Block, error) {
	l.mu.Lock()
	cached := l.blocks[height]
	l.mu.Unlock()

	if cached != nil {
		return cached, nil
	}

	raw, err := l.Client.Block(height)

	if err != nil {
		return nil, fmt.Errorf("%s: block %d: %w", l.ChainName, height, err)
	}

	parsed, err := btcblock.Parse(raw)

	if err != nil {
		return nil, fmt.Errorf("%s: block %d: %w", l.ChainName, height, err)
	}

	if err := parsed.VerifyMerkle(); err != nil {
		return nil, fmt.Errorf("%s: block %d: %w", l.ChainName, height, err)
	}

	l.mu.Lock()
	if l.blocks == nil {
		l.blocks = map[uint32]*btcblock.Block{}
		l.byHash = map[string]*btcblock.Block{}
	}
	l.blocks[height] = parsed
	l.byHash[printHash(parsed.Hash)] = parsed
	l.mu.Unlock()

	return parsed, nil
}

func (l *LightChain) tip() uint32 {
	position, err := l.Client.Position()

	if err != nil {
		return 0
	}

	return position.Tip
}

func (l *LightChain) BlockHash(_ context.Context, height int64) (string, error) {
	if height < 0 {
		return "", fmt.Errorf("%s: negative block height %d", l.ChainName, height)
	}

	parsed, err := l.block(uint32(height))

	if err != nil {
		return "", err
	}

	return printHash(parsed.Hash), nil
}

func (l *LightChain) BlockTxs(_ context.Context, hash string) (*chain.VerboseBlock, error) {
	l.mu.Lock()
	parsed := l.byHash[hash]
	l.mu.Unlock()

	if parsed == nil {
		// The caller names a block by hash; fetch the tip and retry, which is
		// where a just-announced funding or settlement block lives.
		if tipHash, err := l.BlockHash(context.Background(), int64(l.tip())); err == nil &&
			strings.EqualFold(tipHash, hash) {
			l.mu.Lock()
			parsed = l.byHash[hash]
			l.mu.Unlock()
		}
	}

	if parsed == nil {
		return nil, fmt.Errorf("%s: block %s is not cached", l.ChainName, hash)
	}

	height := int64(l.blockHeight(parsed))
	confirmations := int64(0)

	if tip := l.tip(); tip >= uint32(height) {
		confirmations = int64(tip) - height + 1
	}

	verbose := &chain.VerboseBlock{Hash: hash, Height: height, Confirmations: confirmations}

	for _, raw := range parsed.Transactions {
		decoded, err := l.decode(raw)

		if err != nil {
			return nil, err
		}

		verbose.Tx = append(verbose.Tx, *decoded)
	}

	return verbose, nil
}

func (l *LightChain) decode(raw []byte) (*chain.Tx, error) {
	decoded, err := tx.Decode(raw)

	if err != nil {
		return nil, fmt.Errorf("%s: decode transaction: %w", l.ChainName, err)
	}

	id, err := decoded.TxIDHex()

	if err != nil {
		return nil, err
	}

	verbose := &chain.Tx{TxID: id, Hash: id, VSize: int64(len(raw)), Weight: int64(len(raw)) * 4}

	for _, input := range decoded.Inputs {
		verbose.Vin = append(verbose.Vin, chain.Vin{
			TxID:     printTxID(input.Outpoint.Hash),
			Vout:     int64(input.Outpoint.Index),
			Witness:  encodeWitness(input.Witness),
			Sequence: int64(input.Sequence),
		})
	}

	for _, output := range decoded.Outputs {
		amountText, _ := amount.Sats(output.Value).Coin().String(), error(nil)
		out := chain.Vout{Value: amount.Coin(amountText), N: int64(len(verbose.Vout))}
		out.ScriptPubKey.Hex = hex.EncodeToString(output.Script)
		out.ScriptPubKey.Address = l.scriptAddress(output.Script)
		verbose.Vout = append(verbose.Vout, out)
	}

	return verbose, nil
}

func (l *LightChain) DecodeRaw(_ context.Context, hexTx string) (*chain.Tx, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(hexTx))

	if err != nil {
		return nil, fmt.Errorf("%s: decode raw: %w", l.ChainName, err)
	}

	return l.decode(raw)
}

func (l *LightChain) RawTx(_ context.Context, txid, blockHash string) (*chain.Tx, error) {
	if sent, err := l.Wallet.SentTx(l.WalletName, txid); err == nil {

		decoded, err := l.DecodeRaw(context.Background(), sent.Hex)

		if err != nil {
			return nil, err
		}

		if sent.Height > 0 {
			if hash, err := l.BlockHash(context.Background(), int64(sent.Height)); err == nil {
				decoded.BlockHash = hash
				decoded.Confirmations = int64(l.tip()) - int64(sent.Height) + 1
			}
		} else if blockHash != "" {
			// The journal has the bytes but not the height. The caller names the
			// block; the walk back from the tip finds its height, and the height
			// is persisted so the next call need not walk.
			height, ok, err := l.heightOf(blockHash)

			if err != nil {
				return nil, err
			}

			if ok {
				sent.Height = height

				if err := l.Wallet.RecordSent(sent); err != nil {
					return nil, err
				}

				decoded.BlockHash = blockHash
				decoded.Confirmations = int64(l.tip()) - int64(height) + 1
			}
		} else {
			// The wallet sent it, but the domain has not recorded the height
			// yet. The caller needs the verified block, which is at the tip.
			tip := l.tip()

			for height := tip; height > 0 && height+10 > tip && decoded.BlockHash == ""; height-- {
				parsed, err := l.block(height)

				if err != nil {
					continue
				}

				for _, raw := range parsed.Transactions {
					found, err := l.decode(raw)

					if err != nil || !strings.EqualFold(found.TxID, txid) {
						continue
					}

					decoded.BlockHash = printHash(parsed.Hash)
					decoded.Confirmations = int64(tip) - int64(height) + 1

					break
				}
			}
		}

		return decoded, nil
	}

	l.mu.Lock()
	parsed := l.byHash[blockHash]
	l.mu.Unlock()

	if parsed == nil && blockHash != "" {
		// The caller names the block; the cache may not have fetched it yet.
		// Fetch the tip, where a just-announced settlement lives, and retry.
		if tipHash, err := l.BlockHash(context.Background(), int64(l.tip())); err == nil &&
			strings.EqualFold(tipHash, blockHash) {
			l.mu.Lock()
			parsed = l.byHash[printHash(parsedHash(blockHash))]
			l.mu.Unlock()
		}
	}

	if parsed == nil {
		// A counterparty's transaction is in the verified blocks, not in this
		// wallet's send journal. Scan the recent blocks for it.
		if found, err := l.findTx(txid); err == nil && found != nil {
			return found, nil
		}
	}

	if parsed == nil {
		return nil, fmt.Errorf("%s: transaction %s is neither sent nor in a known block", l.ChainName, txid)
	}

	for _, raw := range parsed.Transactions {
		decoded, err := l.decode(raw)

		if err != nil {
			return nil, err
		}

		if strings.EqualFold(decoded.TxID, txid) {
			decoded.BlockHash = blockHash
			decoded.Confirmations = int64(l.tip()) - int64(l.blockHeight(parsed)) + 1

			return decoded, nil
		}
	}

	return nil, fmt.Errorf("%s: transaction %s is not in block %s", l.ChainName, txid, blockHash)
}

// findTx finds a transaction in the recent verified blocks.
func (l *LightChain) findTx(txid string) (*chain.Tx, error) {
	tip := l.tip()

	for height := tip; height > 0 && height+20 > tip; height-- {
		parsed, err := l.block(height)
		if err != nil {
			continue
		}

		for _, raw := range parsed.Transactions {
			decoded, err := l.decode(raw)
			if err != nil || !strings.EqualFold(decoded.TxID, txid) {
				continue
			}

			decoded.BlockHash = printHash(parsed.Hash)
			decoded.Confirmations = int64(tip) - int64(height) + 1

			return decoded, nil
		}
	}

	return nil, nil
}

func (l *LightChain) blockHeight(parsed *btcblock.Block) uint32 {
	l.mu.Lock()
	defer l.mu.Unlock()

	for height, cached := range l.blocks {
		if cached == parsed {
			return height
		}
	}

	return 0
}

// spentScanFrom is the first height a spent check reads for a coin.
//
// The domain does not prune a coin when a later block spends it, so the check
// has to cover the coin's whole life. Clamping to a recent window is what made a
// restored record report a claimed HTLC as funded.
func spentScanFrom(coinHeight, tip uint32) uint32 {
	if coinHeight > tip {
		return tip
	}

	return coinHeight
}

// fallbackScanBlocks bounds the backward scan for an output the wallet has no
// match marker for.
//
// A watched script is matched before its block is scanned, so the missing marker
// is the unusual case: a store that lost them, or an import that has not synced.
// The bound is a day of blocks, long enough for the funding a recovery reads and
// short enough that the scan cannot walk the whole chain.
const fallbackScanBlocks = 288

// journalLookupBlocks bounds the walk that resolves a sent transaction's height
// from a block hash.
//
// A settlement that was just mined is at the tip, so the walk is short. A
// settlement older than the bound has a journaled height by the time it is read,
// which is what the persisted height makes true.
const journalLookupBlocks = 288

// fallbackHeights is the heights to read for an output that is not in the coin
// table.
//
// The match markers answer the question exactly: a marker at height H says the
// watched script appears in block H, and the funding output is in that block.
// They are tried newest first because the output the observer just discovered is
// the one being asked about. Without a marker there is nothing to narrow the
// search with, so the scan walks back from the tip by fallbackScanBlocks.
func (l *LightChain) fallbackHeights(tip uint32) []uint32 {
	matches := l.Wallet.Matches(l.WalletName)
	heights := make([]uint32, 0, len(matches))

	for index := len(matches) - 1; index >= 0; index-- {
		if matches[index] > 0 && matches[index] <= tip {
			heights = append(heights, matches[index])
		}
	}

	//
	// The window is always scanned, after the markers. A marker table that is
	// empty, stale, or matched on another script must not be able to hide an
	// output the old fixed window would have found.
	//
	from := uint32(1)

	if tip > fallbackScanBlocks {
		from = tip - fallbackScanBlocks + 1
	}

	seen := make(map[uint32]bool, len(heights))

	for _, height := range heights {
		seen[height] = true
	}

	for height := tip; height >= from; height-- {
		if !seen[height] {
			heights = append(heights, height)
		}
	}

	return heights
}

// heightOf finds the height of a block by its hash, walking back from the tip.
func (l *LightChain) heightOf(hash string) (uint32, bool, error) {
	tip := l.tip()

	for height := tip; height > 0 && tip-height < journalLookupBlocks; height-- {
		parsed, err := l.block(height)

		if err != nil {
			// A block that cannot be read is not a block without the hash.
			return 0, false, err
		}

		if strings.EqualFold(printHash(parsed.Hash), hash) {
			return height, true, nil
		}
	}

	return 0, false, nil
}

func (l *LightChain) TxOut(_ context.Context, txid string, vout int64) (*chain.TxOut, error) {
	coins, err := l.Wallet.SpendableOn(l.WalletName)

	if err != nil {
		return nil, err
	}

	for _, coin := range coins {
		if !strings.EqualFold(printTxID(coin.TxID), txid) || int64(coin.Vout) != vout {
			continue
		}

		tip := l.tip()

		// The domain does not prune a coin when a later block spends it, so a
		// coin in the table is not proof that the outpoint is unspent. Ask the
		// verified blocks the same question gettxout would.
		// The whole life of the coin, not a recent window: a record can be
		// restored long after the spend, and the 20-block window this used to
		// read reported every older spend as unspent.
		from := spentScanFrom(coin.Height, tip)

		spent, err := l.spentIn(printTxID(coin.TxID), int64(coin.Vout), from, tip)

		if err != nil {
			return nil, err
		}

		if spent {
			return nil, nil
		}

		confirmations := int64(0)

		if coin.Height > 0 && tip >= coin.Height {
			confirmations = int64(tip) - int64(coin.Height) + 1
		}

		amountText, _ := amount.Sats(coin.Value).Coin().String(), error(nil)
		out := &chain.TxOut{Value: amount.Coin(amountText), Confirmations: confirmations}
		out.ScriptPubKey.Address = l.scriptAddress(coin.Script)
		out.ScriptPubKey.Hex = hex.EncodeToString(coin.Script)

		return out, nil
	}

	// A counterparty's funding output is not in this wallet's coin table until
	// the contract is watched. Read it from the verified blocks instead.
	//
	// The watched script was matched before its block was scanned, so the match
	// markers name every height that can hold the transaction. A fixed window
	// from the tip missed a funding older than the window and left the observer
	// with the money locked.
	tip := l.tip()

	for _, height := range l.fallbackHeights(tip) {
		parsed, err := l.block(height)

		if err != nil {
			// A block that cannot be read is not a block without the output.
			return nil, err
		}

		for _, raw := range parsed.Transactions {
			decoded, err := l.decode(raw)

			if err != nil {
				continue
			}

			if !strings.EqualFold(decoded.TxID, txid) {
				continue
			}

			for _, output := range decoded.Vout {
				if output.N != vout {
					continue
				}

				// gettxout hides an output that a later transaction spends;
				// the block scan must do the same or the observer sees a
				// funded HTLC that is already claimed.
				spent, err := l.spentIn(txid, vout, height, tip)

				if err != nil {
					return nil, err
				}

				if spent {
					return nil, nil
				}

				out := &chain.TxOut{
					Value:         output.Value,
					Confirmations: int64(tip) - int64(height) + 1,
				}
				out.ScriptPubKey = output.ScriptPubKey

				return out, nil
			}
		}
	}

	return nil, nil
}

// spentIn reports whether a later block spends one outpoint. The funding
// output's own transaction is skipped: it cannot spend itself, and a txid match
// on its outputs is not a spend.
func (l *LightChain) spentIn(txid string, vout int64, from, tip uint32) (bool, error) {
	if from < 1 {
		from = 1
	}

	for scan := from; scan <= tip; scan++ {
		later, err := l.block(scan)

		if err != nil {
			// A failed read is not the absence of a spend: the caller must
			// hear it rather than see the coin reported unspent.
			return false, err
		}

		for _, laterRaw := range later.Transactions {
			decodedLater, err := l.decode(laterRaw)

			if err != nil || strings.EqualFold(decodedLater.TxID, txid) {
				continue
			}

			for _, in := range decodedLater.Vin {
				if strings.EqualFold(in.TxID, txid) && in.Vout == vout {
					return true, nil
				}
			}
		}
	}

	return false, nil
}

func (l *LightChain) EstimateSmartFee(context.Context, int64) (*chain.FeeEstimate, error) {
	rate := l.FeeRate

	if rate.IsZero() {
		var err error

		rate, err = decimal.Parse("0.00001000")

		if err != nil {
			return nil, err
		}
	}

	return &chain.FeeEstimate{Feerate: json.Number(rate.String()), Blocks: 2}, nil
}

func (l *LightChain) MempoolInfo(context.Context) (*chain.MempoolInfo, error) {
	return &chain.MempoolInfo{
		MempoolMinFee: json.Number("0.00001000"),
		MinRelayTxFee: json.Number("0.00001000"),
	}, nil
}

func (l *LightChain) InMempool(_ context.Context, txid string) (bool, error) {
	sent, err := l.Wallet.SentTx(l.WalletName, txid)

	if err != nil {
		return false, nil
	}

	return sent.Height == 0, nil
}

func (l *LightChain) SendRaw(_ context.Context, hexTx string) (string, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(hexTx))

	if err != nil {
		return "", fmt.Errorf("%s: broadcast: %w", l.ChainName, err)
	}

	if err := l.Client.Broadcast(raw); err != nil {
		return "", fmt.Errorf("%s: broadcast: %w", l.ChainName, err)
	}

	decoded, err := tx.Decode(raw)

	if err != nil {
		// The broadcast already happened. Returning success with an empty txid
		// would have the caller record "" as the settlement's identity.
		return "", fmt.Errorf(
			"%s: broadcast accepted but the transaction cannot be decoded: %w",
			l.ChainName, err,
		)
	}

	txid, err := decoded.TxIDHex()

	if err != nil {
		return "", fmt.Errorf("%s: broadcast accepted but the txid cannot be read: %w", l.ChainName, err)
	}

	// A settlement this wallet broadcast is not in anyone's node wallet, so the
	// journal is the only place recovery can find it. The height is not known
	// yet; RawTx resolves and persists it once a block names it. Address, amount
	// and vout stay zero so a payment match cannot mistake a settlement for a
	// funding.
	if err := l.Wallet.RecordSent(domain.Sent{
		Chain: l.WalletName,
		TxID:  txid,
		Hex:   strings.TrimSpace(hexTx),
	}); err != nil {
		return "", fmt.Errorf("%s: broadcast accepted but the send cannot be journaled: %w", l.ChainName, err)
	}

	return txid, nil
}

func (l *LightChain) CreateRawTransaction(context.Context, []chain.Outpoint, map[string]decimal.Dec) (string, error) {
	return "", fmt.Errorf("%s: the local wallet builds its own transactions", l.ChainName)
}

func (l *LightChain) CreateRawTransactionAt(context.Context, []chain.Outpoint, map[string]decimal.Dec, int64) (string, error) {
	return "", fmt.Errorf("%s: the local wallet builds its own transactions", l.ChainName)
}

func (l *LightChain) ConvertToPSBT(context.Context, string) (string, error) {
	return "", fmt.Errorf("%s: the local wallet signs without a node PSBT", l.ChainName)
}

func (l *LightChain) UtxoUpdatePSBT(context.Context, string, []string) (string, error) {
	return "", fmt.Errorf("%s: the local wallet signs without a node PSBT", l.ChainName)
}

func (l *LightChain) FinalizePSBT(context.Context, string) (*chain.FinalizeResult, error) {
	return nil, fmt.Errorf("%s: the local wallet signs without a node PSBT", l.ChainName)
}

func (l *LightChain) MineToAddress(context.Context, int64, string) ([]string, error) {
	return nil, fmt.Errorf("%s: the head worker does not mine", l.ChainName)
}

// scriptAddress renders the bech32 address of a v0/v1 witness output, or "".
func (l *LightChain) scriptAddress(script []byte) string {
	if l.HRP == "" || len(script) < 4 {
		return ""
	}

	version := byte(0)

	switch {
	case script[0] == 0x00 && script[1] == 0x14 && len(script) == 22:
		version = 0
		script = script[2:]
	case script[0] == 0x00 && script[1] == 0x20 && len(script) == 34:
		version = 0
		script = script[2:]
	case script[0] == 0x51 && script[1] == 0x20 && len(script) == 34:
		version = 1
		script = script[2:]
	default:
		return ""
	}

	address, err := bech32.EncodeSegwit(l.HRP, version, script)

	if err != nil {
		return ""
	}

	return address
}

func parsedHash(hash string) [32]byte {
	var out [32]byte
	raw, err := hex.DecodeString(hash)
	if err != nil || len(raw) != len(out) {
		return out
	}
	for i, b := range raw {
		out[len(out)-1-i] = b
	}
	return out
}

func printHash(id [32]byte) string {
	return printTxID(id)
}

func printTxID(id [32]byte) string {
	reversed := make([]byte, len(id))

	for index := range id {
		reversed[len(id)-1-index] = id[index]
	}

	return hex.EncodeToString(reversed)
}

func encodeWitness(stack [][]byte) []string {
	out := make([]string, 0, len(stack))

	for _, item := range stack {
		out = append(out, hex.EncodeToString(item))
	}

	return out
}
