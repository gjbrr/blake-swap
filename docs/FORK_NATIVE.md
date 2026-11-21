# Fork-native UTXOs: what a swap actually needs

## The model

The swap no longer asks where a coin came from. It asks what the **spending
transaction** commits to.

- **XBT leg.** The XBT wallet signs `SIGHASH_UNIFIED` by default. Any coin —
  shared, pre-fork, post-fork, or XBT-only — can be spent, and the spend is
  invalid on Bitcoin. There is no XBT origin check.
- **BTC leg.** Bitcoin Core has no unified bit, so the BTC wallet signs the
  legacy message. A shared BTC coin is valid on both chains, and the funder may
  spend it on both — that can be intentional. The taker does not need the coin
  to be BTC-only; it needs the signature to be one Bitcoin can verify.
- **Taker check.** The party receiving the counterparty's funding checks the
  signature type before accepting:
  - BLAKE funding: every input signature must be `SIGHASH_UNIFIED` (`0x21`).
  - BTC funding: every input signature must **not** be `SIGHASH_UNIFIED`, so it
    is a Bitcoin-valid legacy signature.
- **No UTXO-origin guard is wired.** Shared and BTC-only coins are both
  acceptable targets on the BTC leg; shared and XBT-only coins are both
  acceptable on the XBT leg.

This is the transaction-level invariant:

> A funding transaction that the receiver accepts must be one the receiver can
> use on the chain it is funding. The receiver checks the signature, not the
> coin's ancestry.

Native ancestry is still a **sufficient** way to make a transaction chain
specific; it is not the only way. `SIGHASH_UNIFIED` is the other way on XBT.

## SIGHASH_UNIFIED

The XBT node implements an opt-in `SIGHASH_UNIFIED` (`0x20`) signature hash,
specified in the node's `doc/unified-sighash.md` (source at
`/home/mleku/s/bitcoinknots/bitcoin`; the BLAKE2b node is built from it):

- a signature with the bit commits to the unified tagged-hash message;
- the bit is opt-in per signature, not a property of the coin;
- a node that does not implement it (Bitcoin Core) computes the legacy message
  for the same byte, so the signature does not verify there;
- the XBT wallet always opts in; `-walletoldsigs` is not allowed on it and the
  Start9 engine refuses a config that sets it;
- **protection attaches to the signature, not the coins**: every output,
  including a pre-fork/shared one, can be spent with an opted-in signature, and
  that spend is invalid on Bitcoin.

The XBT node's wallet and the tinywallet XBT wallet always opt in, so a shared
XBT coin is XBT-only when spent. The regtest **node-wallet** path is the one
exception: the fork is not scheduled, its node wallet signs legacy, and the
taker checks are off there. The tinywallet client itself always opts in.

### What "coins created after the fork" does and does not mean

The spec's sentence is about the **signature hash**, not the validity of the
coin. A post-fork coinbase is an output like any other to the algorithm, but on
Bitcoin the block does not exist, so the outpoint is absent and the spend is
invalid there for a reason that has nothing to do with the sighash. A descendant
of that coinbase is native for the same reason. These coins are already XBT-only;
an opted-in signature is valid but redundant for replay. The same is true,
mirrored, for a post-fork Bitcoin coinbase or its descendants.

The sentence does **not** say every output confirmed after the fork is native. A
transaction confirmed after the fork that spends only pre-fork coins creates a
**shared** output; its entire ancestry is shared. That is the category
`SIGHASH_UNIFIED` protects: the coin remains valid on both chains, but the
opted-in signature makes the spend XBT-only.

Two separate layers:

| layer | question | examples |
|---|---|---|
| coin validity / provenance | is the outpoint, and its ancestry, present on the other chain? | post-fork coinbase or descendant: no, native. pre-fork coin, or post-fork tx spending only pre-fork coins: yes, shared. |
| spend validity | is the transaction invalid on the other chain? | native input absent, `ALL|UNIFIED` signature, or a BTC-only consensus rule: yes. legacy shared spend: no. |

The spec's "no distinction between coins that predate the fork and coins created
after it" says the **first layer is invisible to the signature algorithm**. It
does not say the second layer treats those coins the same.

## What the taker checks

`Engine.RequireUnifiedBlake` and `Engine.RequireLegacyBTC` are set on mainnet by
the CLI and by the browser worker. Both `receiveFunding` and `SyncFunding` (the
recovery path) read the confirmed transaction and check every input's DER
signature, so a recovered funding cannot bypass the live-announcement check:

- **BLAKE**: `requireUnifiedFundingSignatures` requires the last byte of each
  signature to be `0x21`. A legacy signature over a shared coin could be
  replayed on Bitcoin; it is refused.
- **BTC**: `requireLegacyFundingSignatures` refuses a signature whose last byte
  is `0x21`. Bitcoin cannot verify it, and the taker only accepts a funding
  transaction that is valid on Bitcoin. A shared BTC coin is otherwise
  acceptable; the funder may spend the same coin on XBT, intentionally or not.

The checks work for P2WPKH (`[signature, pubkey]`) and P2WSH witnesses (the
signature is the DER item; the witness script is skipped). The funding wallet is
P2WPKH. A witness-less input is refused because the check cannot prove its type;
the swap's wallets produce segwit signatures.

The receiver's check is deliberately on the **counterparty's** funding. The
funder does not need a wallet-wide UTXO scan: the funder chooses the coins and,
for BTC, may spend the same coin on both chains; the taker only needs a
signature that is valid on Bitcoin.

### The earlier strict guard

`pkg/native` still contains the earlier provenance guard: it rejects a wallet
that holds a pre-fork or shared coin, queries the other chain's mempool, chain
and UTXO set, waits a block when a lookup is missing, and walks ancestry. It was
the first implementation of the strict rule and its tests are still useful. It is
**not wired into the CLI or the app now**: the CLI's `NativeBlake`/`NativeBTC`
fields are nil on mainnet, and the taker signature checks replace it. A caller
that wants the older whole-wallet safety can still set the fields.

The strict rule was sufficient but not necessary; keeping it as an optional
extra is different from claiming it is the only safe rule.

## Client wallet

The application's wallet is **tinywallet**. The tinywallet transaction package
implements the unified digest and signing for P2WPKH and P2WSH, validated
against the node's `unified_sighash.json` vectors (ALL and
ALL|ANYONECANPAY, segwit v0). The wallet profile's `UnifiedSighash` selects it
for the XBT profile on a scheduled fork; tinywallet's domain `Send` and `SignPSBT` pass
that choice through; its PSBT signer has
`SignUnified`/`SignWithContractsUnified`; and `pkg/localwallet` uses the domain
for both funding (`Send`) and HTLC spend PSBTs.

The XBT profile signs unified whenever the fork is scheduled; there is no
legacy mode to select on mainnet. The regtest profile has no scheduled fork and
signs legacy for the rig. Its
`Native` filter does not exclude pre-fork coins: the spend itself is XBT-only.
The BTC profile stays legacy. Use a **new tinywallet seed** for swap funds;
reusing a seed from an existing chain wallet is not recommended.

Tests include the node's vectors, a real XBT send from a pre-fork coin whose
witness verifies over the unified digest and not over BIP143, and unified HTLC
claim/refund signatures.

## Node and gateway configuration

Both nodes should have:

```text
txindex=1          # confirmed getrawtransaction by txid
persistmempool=1   # keep the mempool across restarts
```

The mempool size is not symmetric:

| node | `maxmempool` | reason |
|---|---:|---|
| Bitcoin Core (BTC) | 1024 MiB | a >500 MB backlog has been observed; the default 300 MiB evicts low-fee transactions |
| BLAKE2b Knots (XBT) | 100 MiB | the fork's backlog is extremely rare; 100 MiB is ample and leaves memory for the chain and filters |

The local rig writes those values: 1 GiB for BTC, 100 MiB for BLAKE. The Start9
setup script in `../blake-swap-startos/scripts/setup-shared-chain` writes the
Core value and documents the Knots value.

**The mempools must be visible on both nodes behind the gateway.** For a client
that reads the chain through the tunnel, start `nostrino-bridge` with the
mempool commands as well as the block commands:

```text
-allow-command getdata,block,mempool,inv,tx
```

The bridge's default is handshake and header/filter requests only; without
`mempool`/`inv`/`tx` a tunneled client cannot see the backlog that the signature
and replay checks refer to. The swap engine that runs next to the nodes uses the
node RPC directly, and its proxy allowlist already includes
`getmempoolentry`, `getmempoolinfo` and `getrawtransaction`.

## Remaining risks

- **The BTC funder's shared coin.** A shared BTC coin spent with a legacy
  signature is valid on both chains. That may be exactly what the funder wants:
  the same coin moved on both chains. The taker accepts it because the signature
  is valid on Bitcoin. A funder who does not want the same spend to exist on
  XBT should use a BTC-only coin or a BTC-only differentiator. The BIP-110
  OP_RETURN cap (83 bytes) is consensus-valid on BTC only if it is not relayed
  by Core's default 83-byte datacarrier policy; it is not a reliable default.
- **XBT signing option.** `walletoldsigs=1` is not allowed on the XBT wallet.
  On a scheduled fork the XBT wallet signs unified; the Start9 engine refuses the option,
  the Go CLI checks a local BLAKE datadir's `bitcoin.conf`, and the taker
  rejects a legacy BLAKE funding. There is no user-facing legacy mode. A remote
  node's config is not readable from the CLI, so the taker check is the backstop
  there.
- **Taker check scope.** The check covers the counterparty's funding, not every
  later claim/refund. The XBT wallet signs those opted in as well; the BTC
  wallet signs them legacy. A shared funding is the replay-critical one.
- **Regtest.** The taker checks are off because the fork is not scheduled and
  the rig's chains share no pre-fork history. The local flow still exercises the
  legacy path, not the mainnet signature type.
- **The older guard.** `pkg/native` is optional now; its mempool wait and
  ancestry walk are not on the active funding path. If it is re-enabled, it is
  stricter than the taker rule and will refuse shared coins the taker accepts.
- **Start9 Python engine.** The Python engine now has the same taker checks:
  BLAKE funding must be `0x21`, BTC funding must not be, and it refuses
  `walletoldsigs=1` in the local XBT config. Its local regtest rig bypasses
  the taker checks because the fork is not scheduled there.

## What was verified

- The node's `unified_sighash.json` vectors for `ALL|UNIFIED` and
  `ALL|ANYONECANPAY|UNIFIED`, segwit v0, match the tinywallet digest.
- A tinywallet XBT send from a pre-fork coin verifies over the unified digest
  and does not verify over BIP143.
- `requireUnifiedFundingSignatures` and `requireLegacyFundingSignatures` cover
  unified, legacy and witness-less inputs, and P2WSH witness layouts.
- The full tinywallet test suite passes; the swap builds and its package tests
  pass; the regtest CLI flow is unchanged because both taker checks are off
  there.
- The full Go CLI suite, including both parity walks, passes (about 250 s).
- `scripts/cli-flow all` passes all five scenarios — happy, refund, recovery,
  market and nostrino — with `failed: none`.
- The Start9 Python black-box suite runs against the local rig now; the full
  `all` suite passes 86/86, including happy, refund, race, market, pending and
  reorg scenarios. The concurrent-funding race also passes on its own.
- The local rig has BTC `maxmempool=1024 MiB` and BLAKE `maxmempool=100 MiB`,
  `txindex=1`, `persistmempool=1` on both.
