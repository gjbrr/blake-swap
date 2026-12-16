package localwallet

import (
	"context"
	"fmt"

	"github.com/gjbrr/blake-swap/pkg/amount"
	"github.com/gjbrr/blake-swap/pkg/chain"
	"github.com/gjbrr/blake-swap/pkg/contract"
	"github.com/gjbrr/blake-swap/pkg/decimal"
	"github.com/gjbrr/blake-swap/pkg/walletdep"

	"git.smesh.lol/tinywallet/pkg/psbt"
	"git.smesh.lol/tinywallet/pkg/script"
)

// Node is the swap's node surface with its wallet half backed by tinywallet.
//
// Everything that is a chain read — headers, blocks, transactions, fee estimates, raw
// broadcast — stays on the node, because the light client is the chain read. Everything that
// is a wallet operation is answered by Wallet. What has no local equivalent refuses with
// walletdep.Refuse, naming the operation, instead of looking like a broken node.
type Node struct {
	// Chain is the node the chain reads go to. A *chain.Node is the CLI and
	// regtest implementation; the head worker supplies one backed by the
	// tinywallet domain.
	Chain Chain
	// Wallet is the local wallet.
	Wallet Wallet
}

// New builds the adapter.
func New(node Chain, wallet Wallet) *Node { return &Node{Chain: node, Wallet: wallet} }

// Compile-time proof that the adapter is the engine's node surface.
var _ interface {
	Bind(string) chain.Wallet
	Height(context.Context) (int64, error)
} = (*Node)(nil)

// Bind names the wallet a flow asked for. The local wallet is one wallet, so the name is only
// carried for messages; a flow that asks for two different wallets is asking for the node's
// wallet service, which this build does not have.
func (n *Node) Bind(wallet string) chain.Wallet {
	return &boundWallet{node: n, name: wallet}
}

// Height is the wallet chain's verified tip.
func (n *Node) Height(ctx context.Context) (int64, error) {
	return n.Chain.Height(ctx)
}

// ListWallets has no local meaning: there is one wallet and it is not a node wallet.
func (n *Node) ListWallets(context.Context) ([]string, error) {
	return nil, walletdep.Refuse("listwallets")
}

// EnsureWallet would create a node wallet; the wallet already exists locally.
func (n *Node) EnsureWallet(context.Context, string, bool) error {
	return walletdep.Refuse("ensurewallet")
}

// GetWalletInfo describes a node wallet; there is none.
func (n *Node) GetWalletInfo(context.Context, string) (*chain.WalletInfo, error) {
	return nil, walletdep.Refuse("getwalletinfo")
}

// ChainInfo is the node's own chain description and is only used to decide a rescan start for
// a descriptor import, which this build does not do.
func (n *Node) ChainInfo(context.Context) (*chain.ChainInfo, error) {
	return nil, walletdep.Refuse("getblockchaininfo-for-import")
}

// DescriptorInfo is the node's descriptor compiler. The local contract is derived from its
// terms (claim key, refund key, secret hash, locktime), not from a descriptor.
func (n *Node) DescriptorInfo(context.Context, string) (*chain.DescriptorInfo, error) {
	return nil, walletdep.Refuse("getdescriptorinfo")
}

// DeriveAddresses is the node's descriptor-to-address step, for the same reason.
func (n *Node) DeriveAddresses(context.Context, string) ([]string, error) {
	return nil, walletdep.Refuse("deriveaddresses")
}

// DeriveHTLC builds a contract from its terms, which is what the engine asks a node's
// descriptor compiler for. It is the local half of contract.Derive.
func (n *Node) DeriveHTLC(ctx context.Context, ch chain.Chain, terms contract.Terms) (contract.LocalContract, error) {
	derived, err := n.Wallet.Derive(ctx, string(ch), HTLCTerms{
		Claimer:    terms.Claimer,
		Refunder:   terms.Refunder,
		SecretHash: terms.SecretHash,
		Locktime:   terms.Locktime,
	})

	if err != nil {
		return contract.LocalContract{}, err
	}

	return contract.LocalContract{Address: derived.Address, Script: derived.Script}, nil
}

// TxOut is a chain read.
func (n *Node) TxOut(ctx context.Context, txid string, vout int64) (*chain.TxOut, error) {
	return n.Chain.TxOut(ctx, txid, vout)
}

// RawTx is a chain read.
func (n *Node) RawTx(ctx context.Context, txid, blockHash string) (*chain.Tx, error) {
	return n.Chain.RawTx(ctx, txid, blockHash)
}

// DecodeRaw is a chain read.
func (n *Node) DecodeRaw(ctx context.Context, hexTx string) (*chain.Tx, error) {
	return n.Chain.DecodeRaw(ctx, hexTx)
}

// EstimateSmartFee is a chain read.
func (n *Node) EstimateSmartFee(ctx context.Context, confTarget int64) (*chain.FeeEstimate, error) {
	return n.Chain.EstimateSmartFee(ctx, confTarget)
}

// MempoolInfo is a chain read.
func (n *Node) MempoolInfo(ctx context.Context) (*chain.MempoolInfo, error) {
	return n.Chain.MempoolInfo(ctx)
}

// MineToAddress is the regtest rig's command, and it is the node's, not a wallet's.
func (n *Node) MineToAddress(ctx context.Context, blocks int64, address string) ([]string, error) {
	return n.Chain.MineToAddress(ctx, blocks, address)
}

// BlockHash is a chain read.
func (n *Node) BlockHash(ctx context.Context, height int64) (string, error) {
	return n.Chain.BlockHash(ctx, height)
}

// BlockTxs is a chain read.
func (n *Node) BlockTxs(ctx context.Context, hash string) (*chain.VerboseBlock, error) {
	return n.Chain.BlockTxs(ctx, hash)
}

// WalletTx reconstructs what a wallet transaction must say from the chain and the wallet's own
// coins: the raw hex comes from the node, the block hash from the transaction's confirmation.
func (n *Node) WalletTx(ctx context.Context, txid string) (*chain.WalletTx, error) {
	hexTx, err := n.Wallet.RawTx(ctx, n.Chain.Name(), txid)

	if err != nil {
		return nil, err
	}

	return &chain.WalletTx{TxID: txid, Hex: hexTx}, nil
}

// WalletTxIn reads a named node wallet, which this build does not have.
func (n *Node) WalletTxIn(context.Context, string, string) (*chain.WalletTx, error) {
	return nil, walletdep.Refuse("gettransaction")
}

// InMempool is a chain read.
func (n *Node) InMempool(ctx context.Context, txid string) (bool, error) {
	return n.Chain.InMempool(ctx, txid)
}

// CreateRawTransaction is a chain-level builder: it needs no key.
func (n *Node) CreateRawTransaction(ctx context.Context, inputs []chain.Outpoint, outputs map[string]decimal.Dec) (string, error) {
	return n.Chain.CreateRawTransaction(ctx, inputs, outputs)
}

// CreateRawTransactionAt is the same builder with a locktime.
func (n *Node) CreateRawTransactionAt(ctx context.Context, inputs []chain.Outpoint, outputs map[string]decimal.Dec, lockTime int64) (string, error) {
	return n.Chain.CreateRawTransactionAt(ctx, inputs, outputs, lockTime)
}

// ConvertToPSBT is a chain-level conversion.
func (n *Node) ConvertToPSBT(ctx context.Context, hexTx string) (string, error) {
	return n.Chain.ConvertToPSBT(ctx, hexTx)
}

// UtxoUpdatePSBT fills in witness UTXOs and scripts; it needs no key.
func (n *Node) UtxoUpdatePSBT(ctx context.Context, psbt string, descriptors []string) (string, error) {
	return n.Chain.UtxoUpdatePSBT(ctx, psbt, descriptors)
}

// FinalizePSBT is a chain-level finaliser; it needs no key.
func (n *Node) FinalizePSBT(ctx context.Context, psbt string) (*chain.FinalizeResult, error) {
	return n.Chain.FinalizePSBT(ctx, psbt)
}

// SendRaw is a chain-level broadcast.
func (n *Node) SendRaw(ctx context.Context, hexTx string) (string, error) {
	return n.Chain.SendRaw(ctx, hexTx)
}

// maxSettlementPercent is the largest fee a settlement may pay, as a percentage of its inputs.
const maxSettlementPercent = 10

// policyForPSBT bounds a signing request by what the PSBT itself says it may spend.
//
// The bound is not a guess about the fee: it is the wallet's own rule about what it will sign
// without being asked. A PSBT whose inputs have no amounts cannot be bounded, so it is refused
// rather than signed blind.
func policyForPSBT(raw []byte) (Policy, error) {
	file, err := psbt.Read(raw)

	if err != nil {
		return Policy{}, fmt.Errorf("localwallet: %w", err)
	}

	if len(file.Inputs) == 0 {
		return Policy{}, fmt.Errorf("localwallet: a psbt with no inputs")
	}

	var total uint64

	for _, input := range file.Inputs {
		if len(input.ScriptPubKey) == 0 {
			return Policy{}, fmt.Errorf("localwallet: an input has no witness utxo, so the spend is unbounded")
		}

		total += input.Amount
	}

	if total == 0 {
		return Policy{}, fmt.Errorf("localwallet: a psbt whose inputs hold nothing")
	}

	return Policy{MaxSpend: total, MaxFee: total * maxSettlementPercent / 100}, nil
}

// boundWallet is one name bound to the local wallet.
type boundWallet struct {
	node *Node
	name string
}

// Name is the name the flow asked for.
func (w *boundWallet) Name() string { return w.name }

// Balances is the sum of the chain's own coins, as an exact decimal.
func (w *boundWallet) Balances(ctx context.Context) (*chain.Balances, error) {
	coins, err := w.node.Wallet.Coins(ctx, w.node.Chain.Name())

	if err != nil {
		return nil, err
	}

	var total uint64

	for _, coin := range coins {
		total += coin.Value
	}

	return chain.BalancesFromTrusted(fmt.Sprintf("%d.%08d", total/100_000_000, total%100_000_000)), nil
}

// Tx reconstructs a transaction from the chain, which is where its bytes are.
func (w *boundWallet) Tx(ctx context.Context, txid string) (*chain.WalletTx, error) {
	return w.node.WalletTx(ctx, txid)
}

// ListTransactions reports the coins the wallet holds and the payments it made.
//
// A send is not a coin, and this build has no node wallet history to search, so
// the journal is the only place funding recovery can find one. Without it a
// crash between broadcast and record made the retry fund a second HTLC.
func (w *boundWallet) ListTransactions(ctx context.Context, count, skip int64) ([]chain.WalletEntry, error) {
	coins, err := w.node.Wallet.Coins(ctx, w.node.Chain.Name())

	if err != nil {
		return nil, err
	}

	entries := make([]chain.WalletEntry, 0, len(coins))

	for _, coin := range coins {
		amountText, err := amount.Sats(coin.Value).Coin().String(), error(nil)

		if err != nil {
			return nil, err
		}

		entries = append(entries, chain.WalletEntry{
			Category: "receive",
			Amount:   amount.Coin(amountText),
			TxID:     coin.TxID,
			Vout:     int64(coin.Vout),
		})
	}

	sends, err := w.node.Wallet.Sents(ctx, w.node.Chain.Name())

	if err != nil {
		return nil, err
	}

	for _, sent := range sends {
		// A wallet reports a send as a negative amount; the recovery scan
		// compares magnitudes and decodes the transaction before believing it.
		entries = append(entries, chain.WalletEntry{
			Category: "send",
			Address:  sent.Address,
			Amount:   amount.Coin("-" + amount.Sats(int64(sent.Amount)).Coin().String()),
			TxID:     sent.TxID,
			Vout:     int64(sent.Vout),
		})
	}

	return entries, nil
}

// AddressInfo reports one of the wallet's own addresses.
func (w *boundWallet) AddressInfo(ctx context.Context, address string) (*chain.AddressInfo, error) {
	text, pubkey, err := w.node.Wallet.Address(ctx, w.node.Chain.Name())

	if err != nil {
		return nil, err
	}

	return &chain.AddressInfo{Address: text, Pubkey: fmt.Sprintf("%x", pubkey), IsMine: true}, nil
}

// ImportDescriptor turns the descriptor into the contract's output script and adds it to the
// wallet's own watch set. The local wallet has no node descriptor wallet; the watch is how it
// later sees the funding output.
func (w *boundWallet) ImportDescriptor(
	ctx context.Context, descriptor string, when chain.ImportWhen,
) (*chain.ImportResult, error) {
	terms, err := ParseDescriptor(descriptor)

	if err != nil {
		return nil, fmt.Errorf("localwallet: importdescriptors: %w", err)
	}

	witness, err := script.HTLC(terms.Claimer, terms.Refunder, terms.SecretHash, terms.Locktime)

	if err != nil {
		return nil, fmt.Errorf("localwallet: importdescriptors: %w", err)
	}

	if err := w.node.Wallet.Watch(ctx, w.node.Chain.Name(), script.P2WSH(witness)); err != nil {
		return nil, fmt.Errorf("localwallet: importdescriptors: %w", err)
	}

	// The funding block may already have been scanned for the wallet's own
	// coins. Any import that is not "now" is restoring history, and the watch
	// is what makes the HTLC output visible: the scan must start again from the
	// import's height, or from the beginning when the record carries no anchor.
	// Skipping the rewind leaves the marker in place, so the block is never
	// rescanned and the engine funds a second HTLC.
	if !when.Now {
		height := uint32(0)

		if when.Height > 0 {
			height = uint32(when.Height)
		}

		if err := w.node.Wallet.Rewind(ctx, w.node.Chain.Name(), height); err != nil {
			return nil, fmt.Errorf("localwallet: importdescriptors: %w", err)
		}
	}

	return &chain.ImportResult{Success: true}, nil
}

// ImportDescriptor imports a descriptor into one of this wallet's chains. It is the
// fund package's WatchImporter capability: the local wallet is its own watch-only
// wallet, so there is no node wallet to create or check first.
func (n *Node) ImportDescriptor(
	ctx context.Context, wallet, descriptor string, when chain.ImportWhen,
) (*chain.ImportResult, error) {
	return n.Bind(wallet).ImportDescriptor(ctx, descriptor, when)
}

// SendToAddress pays from the wallet's own coins.
func (w *boundWallet) SendToAddress(ctx context.Context, address string, sats amount.Sats, feeRate *decimal.Dec) (string, error) {
	// The local wallet takes an explicit fee: a one-input, two-output P2WPKH spend is about
	// 167 vbytes once the witness is counted, so a rate in sat/vB times 200 is the fee with a
	// small margin. Without a rate the fee is a flat 1000 sat; the policy carries the ceiling
	// either way.
	fee := uint64(1_000)

	if feeRate != nil {
		perKB, err := feeRate.Fixed(0)

		if err != nil {
			return "", err
		}

		var rate uint64

		if _, err := fmt.Sscanf(perKB, "%d", &rate); err == nil && rate > 0 {
			fee = rate * 200
		}
	}

	coins, err := w.node.Wallet.Coins(ctx, w.node.Chain.Name())

	if err != nil {
		return "", err
	}

	var balance uint64

	for _, coin := range coins {
		balance += coin.Value
	}

	return w.node.Wallet.Send(ctx, w.node.Chain.Name(), address, uint64(sats), fee, Policy{
		MaxSpend: balance,
		MaxFee:   fee,
	})
}

// NewAddress returns the wallet's next address.
func (w *boundWallet) NewAddress(ctx context.Context) (string, error) {
	text, _, err := w.node.Wallet.Address(ctx, w.node.Chain.Name())

	return text, err
}

// Decode is a chain read.
func (w *boundWallet) Decode(ctx context.Context, hexTx string) (*chain.Tx, error) {
	return w.node.Chain.DecodeRaw(ctx, hexTx)
}

// ProcessPSBT signs with the wallet's own keys.
func (w *boundWallet) ProcessPSBT(ctx context.Context, raw, sighash string) (*chain.ProcessPSBTResult, error) {
	// A node-driven settlement hands the wallet a PSBT it built: the wallet may spend at most
	// the inputs that PSBT already names, and pay at most a tenth of them as fee. That is the
	// decision an empty policy left open — an unbounded signer is one that signs whatever it
	// is handed.
	policy, err := policyForPSBT([]byte(raw))

	if err != nil {
		return nil, err
	}

	signed, count, err := w.node.Wallet.SignPSBT(ctx, w.node.Chain.Name(), []byte(raw), policy)

	if err != nil {
		return nil, err
	}

	if count == 0 {
		return nil, fmt.Errorf("localwallet: the wallet signed none of this psbt")
	}

	return &chain.ProcessPSBTResult{PSBT: string(signed), Complete: false}, nil
}
