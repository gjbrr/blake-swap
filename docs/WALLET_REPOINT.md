# Re-pointing the swap at the local wallet

The CLI and the rig run against a node that is also its own wallet. The browser has no such
node: the keys are in tinywallet, and every `callWithWallet` path refuses in that build. This is
the map of what the three flows actually call, what answers it now, and what still has no local
equivalent.

`pkg/localwallet` is the second implementation of the engine's node surface. Chain reads go to
the node (the light client is the chain read); wallet operations go to the local wallet over its
channel; the rest refuse by name through `pkg/walletdep`.

## The map

Wallet-scoped on `chain.Wallet` (must be local or refused):

| method | used by | now |
| --- | --- | --- |
| `SendToAddress` | fund | local: `domain.Send` (build, sign, broadcast) |
| `Balances` | fund preflight | local: sum of the chain's own coins |
| `ListTransactions` | fund recovery | local: the wallet's receive entries (a send journal is still needed for full recovery) |
| `Tx` | fund locate/receipt | local: the wallet's raw hex for what it sent |
| `Decode` | fund settle | node: `decoderawtransaction` is not a wallet call |
| `AddressInfo` | engine key naming | local: the next address and its pubkey |
| `NewAddress` | fund | local: the next receive address |
| `ImportDescriptor` | fund watch-only | local: parses the descriptor and adds its output script to the watch set |
| `ProcessPSBT` | settle | local: `domain.SignPSBT` (P2WPKH; P2WSH HTLC inputs next) |

Node-wide on the three `Node` interfaces (stay on the node):

`Height` (wallet tip for the engine), `BlockHash`, `BlockTxs`, `RawTx`, `TxOut`, `DecodeRaw`,
`EstimateSmartFee`, `MempoolInfo`, `CreateRawTransaction`, `CreateRawTransactionAt`,
`ConvertToPSBT`, `UtxoUpdatePSBT`, `FinalizePSBT`, `SendRaw`, `InMempool`, `MineToAddress`
(rig only).

Refused by name (no local equivalent):

`ListWallets`, `EnsureWallet`, `GetWalletInfo`, `ChainInfo`, `DescriptorInfo`,
`DeriveAddresses`, `WalletTxIn`.

The last two of the local derivations replace their node counterparts: a contract is derived
from its terms through `domain.DeriveHTLC` (pinned to the node's compiled vector), and a
contract is watched through `domain.WatchHTLC`, so neither `getdescriptorinfo` nor
`importdescriptors` is needed.

## The fork rule the BLAKE leg depends on

At the fork there are no new coins. Every UTXO that existed then exists on both chains and is
Bitcoin; only the coinbases mined after it, and what spends them, are BLAKE. A **legacy** BLAKE
spend from a pre-fork coin would exchange Bitcoin for Bitcoin. `wallet.Profile.ForkHeight`
records the boundary, and a legacy profile's `domain.SpendableOn`/`domain.Send` exclude a pre-fork
coin with `ErrNotNative`.

The XBT wallet is no longer legacy. It always signs `SIGHASH_UNIFIED`, which makes the spend
invalid on Bitcoin regardless of the coin's ancestry.
`wallet.Profile.UnifiedSighash()` is always true for the XBT profile, `domain.Send` and
`domain.SignPSBT` use the unified digest, and `Native` does not filter pre-fork coins there. A pre-fork
coin spent by the XBT wallet is therefore safe. The **BTC** wallet has no unified bit; a pre-fork
or otherwise shared BTC coin can be spent on both chains, and the funder may intend that. The
taker only requires the BTC signature to be a Bitcoin-valid legacy signature. The optional
`pkg/native` guard is not wired into the CLI or the app.
The XBT profile no longer branches on the fork height. The old height rule remains for a legacy
profile; the regtest node-wallet path still signs legacy and its swap flow bypasses the taker
checks.

## What remains

1. A channel client in this repo (or tinywallet importing the flows) that implements
   `localwallet.Wallet` over the wallet worker, so `WalletTx` can be answered from the wallet's
   own send journal.
2. P2WSH signing for HTLC claim and refund. The engine's own `AddressInfo` doc decides the key:
   the contract names the wallet's address pubkey, so the wallet signs with a key it already
   derives — no key is passed over the channel.
3. The two-chain rig proof: fund and settle an HTLC with this adapter, no wallet RPC.

## The engine's claim and refund, proved on both chains

`TestSettleAClaimThroughTheEngine` and `TestRefundThroughTheEngine` (in `pkg/localwallet`) run
`fund.Fund`, `settle.Claim` and `settle.Refund` against a wallet that holds the keys itself, on
btc and blake, and check the payout coin and that the contract is spent. No node wallet RPC is
in the path. Two failures during that work are worth recording because they were real bugs and
not test noise:

- The contract's claim branch is `OP_SIZE 32`, so a preimage of any other length signs a witness
  that verifies locally and is rejected by every node. `settle.Claim` now refuses a preimage that
  is not 32 bytes, and `tx.SignHTLCClaim` refuses it too, before a signature exists.
- A refund failed on blake with "Negative locktime" and passed on btc. The locktime was 43,283
  (`0xa913`); a script number's top byte with the high bit set reads as negative, so the encoding
  needs a zero pad. btc's height happened to make a positive number, so the byte-for-byte vector
  never covered it. Fixed in `tinywallet/pkg/script` and `pkg/psbt`, with boundary tests.

The rig tests also wait for the wallet's verified tip to reach the node's height before using a
freshly mined block: a sync that stops short returns successfully, and the coin it just funded is
then simply not there yet.

## The end state

- Claim and refund of a wallet-held HTLC, on btc and blake, through the engine, with no wallet RPC:
  `TestSettleAClaimThroughTheEngine`, `TestRefundThroughTheEngine`, `TestFundAndSettleAnHTLC`,
  `TestFundThroughTheEngine` — all green run alone (`go test ./pkg/localwallet/ ./pkg/settle/` with
  `NOSTRINO_RIG=1`, 218 s).
- A node-driven settlement now signs within a bound derived from the PSBT itself (its inputs, and
  at most a tenth as fee) instead of the empty policy.
- The reference rig suites need the rig exclusively: `TestCrossImplRefundBothLegs`,
  the settlement durability suite and `TestHTLCKeyRecoverySuite` pass when run alone (214 s), and fail,
  with errors about transactions the node's wallet does not know, when another rig test is mining
  beside them. The whole `internal/rigsuites` package is longer than a 25-minute window and should
  be given its own.
