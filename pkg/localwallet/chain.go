package localwallet

import (
	"context"

	"github.com/gjbrr/blake-swap/pkg/chain"
	"github.com/gjbrr/blake-swap/pkg/decimal"
)

// Chain is the node surface the local adapter reads the chain through.
//
// A *chain.Node implements it for the CLI and the regtest tests. The head
// worker implements it from the tinywallet domain's chain client and block
// store, so the swap engine never opens JSON-RPC inside the wasm worker.
type Chain interface {
	// Name is the chain the node follows ("btc" or "blake").
	Name() string
	// Height is the chain tip, which is not the wallet's last synced tip.
	Height(ctx context.Context) (int64, error)

	BlockHash(ctx context.Context, height int64) (string, error)
	BlockTxs(ctx context.Context, hash string) (*chain.VerboseBlock, error)
	DecodeRaw(ctx context.Context, hexTx string) (*chain.Tx, error)
	RawTx(ctx context.Context, txid, blockHash string) (*chain.Tx, error)
	TxOut(ctx context.Context, txid string, vout int64) (*chain.TxOut, error)

	CreateRawTransaction(ctx context.Context, inputs []chain.Outpoint, outputs map[string]decimal.Dec) (string, error)
	CreateRawTransactionAt(ctx context.Context, inputs []chain.Outpoint, outputs map[string]decimal.Dec, lockTime int64) (string, error)
	ConvertToPSBT(ctx context.Context, hexTx string) (string, error)
	UtxoUpdatePSBT(ctx context.Context, psbt string, descriptors []string) (string, error)
	FinalizePSBT(ctx context.Context, psbt string) (*chain.FinalizeResult, error)

	EstimateSmartFee(ctx context.Context, confTarget int64) (*chain.FeeEstimate, error)
	MempoolInfo(ctx context.Context) (*chain.MempoolInfo, error)
	InMempool(ctx context.Context, txid string) (bool, error)

	SendRaw(ctx context.Context, hexTx string) (string, error)
	MineToAddress(ctx context.Context, blocks int64, address string) ([]string, error)
}

var _ Chain = (*chain.Node)(nil)
