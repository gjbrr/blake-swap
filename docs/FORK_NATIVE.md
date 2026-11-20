# Fork-native UTXOs: the strict rule and its enforcement

## The rule

A swap leg may only spend a UTXO that is **not valid on the other chain**.

At the XBT fork there are no new coins below the fork: every pre-fork UTXO is
Bitcoin on both chains. What is native to one chain is:

- a coinbase mined **after** the fork on that chain, and
- a transaction that spends such a coinbase (directly or through a chain of
  descendants),

because that outpoint does not exist on the other chain and the spending
transaction is therefore invalid there.

A transaction confirmed **after** the fork is not automatically native. A
post-fork transaction that spends only pre-fork coins is valid on both chains
and can be replayed. Its outputs are shared, even though their confirming height
is above the fork. A transaction that spends a post-fork coinbase **and** some
pre-fork coins is native: the coinbase input does not exist on the other chain,
so the whole transaction is invalid there. That is the distinction between a
"mingled" transaction that is safe and a post-fork transaction that is not.

The strict statement used by the guard is: **no UTXO that is valid on both
chains may be a swap candidate.**

That is a **sufficient** rule, not the only one. Replay protection is a property
of the **spending transaction**, not of the coin's ancestry. A transaction can be
made invalid on the other chain by a signature or by a consensus rule even when
the coin it spends is shared. The XBT node implements exactly that.

### Replay protection is a transaction property

The XBT fork has an opt-in **`SIGHASH_UNIFIED`** (`0x20`) signature hash. It is
specified in the node's `doc/unified-sighash.md` (the source is at
`/home/mleku/s/bitcoinknots/bitcoin`; the BLAKE2b node is built from it). The
important properties are:

- a signature that sets the bit commits to the unified tagged-hash message;
- the bit is **opt-in per signature**, not a property of the coin;
- a node that does not implement it (Bitcoin Core) computes the legacy message
  for the same byte, so the signature does not verify there;
- signing opts in by default wherever the fork is scheduled; `-walletoldsigs`
  is the explicit opt-out;
- **protection attaches to the signature, not to the coins**: every output,
  including a pre-fork/shared one, can be spent with an opted-in signature, and
  that spend is invalid on Bitcoin.

So a shared XBT UTXO spent by the XBT wallet, which signs opted-in by default on
mainnet, is already replay-protected. It is not necessary for that coin to have
post-fork ancestry. The screenshot's categorical point is correct: provenance
and replay protection are different tools.

#### The client wallet

The tinywallet transaction package implements the unified digest and signing for both P2WPKH and P2WSH,
validated against the node's `unified_sighash.json` vectors (ALL and
ALL|ANYONECANPAY, segwit v0). The wallet profile's `UnifiedSighash` selects it for
the forked chain when the fork is scheduled; tinywallet's domain `Send` and `SignPSBT` pass that choice through; its PSBT
signer has `SignUnified`/`SignWithContractsUnified`; and `pkg/localwallet` uses
the domain for both funding (`Send`) and HTLC spend PSBTs. The BTC profile stays legacy.

Tests include the node's vectors, a real XBT send whose witness verifies over the
unified digest and not over BIP143, and unified HTLC claim/refund signatures.

#### What "coins created after the fork" does and does not mean

The spec's sentence is about the **signature hash**, not about the validity of
the coin. A post-fork coinbase is an output like any other to the algorithm, but
on Bitcoin the block does not exist, so the outpoint is absent and the spend is
invalid there for a reason that has nothing to do with the sighash. A descendant
of that coinbase is native for the same reason: its input is absent on Bitcoin.
These coins are already XBT-only; an opted-in signature is valid but redundant
for replay. The same is true, mirrored, for a post-fork Bitcoin coinbase or its
descendants: they are already BTC-only, and Bitcoin Core signs legacy because it
has no unified bit.

The sentence does **not** say every output confirmed after the fork is native. A
transaction confirmed after the fork that spends only pre-fork coins creates a
**shared** output; its entire ancestry is shared. That is the category
`SIGHASH_UNIFIED` protects: the coin remains valid on both chains, but the
opted-in signature makes the spend XBT-only. The guard classifies that category
as non-native and rejects it conservatively; the chain-bound funding path would
allow it.

Two separate layers:

| layer | question | examples |
|---|---|---|
| coin validity / provenance | is the outpoint, and its ancestry, present on the other chain? | post-fork coinbase or descendant: no, native. pre-fork coin, or post-fork tx spending only pre-fork coins: yes, shared. |
| spend validity | is the transaction invalid on the other chain? | native input absent, `ALL|UNIFIED` signature, or a BTC-only consensus rule: yes. legacy shared spend: no. |

The spec's "no distinction between coins that predate the fork and coins created
after it" says the **first layer is invisible to the signature algorithm**. It
does not say the second layer treats those coins the same, and it does not turn
a post-fork coinbase or a shared descendant into a coin valid on both chains.

The reverse direction is not symmetric. Bitcoin Core does not implement the
unified sighash, and a BTC wallet signs the legacy message. A shared BTC UTXO
spent from Bitcoin Core is valid on both chains unless the transaction is
invalid on XBT for another consensus reason. The BIP-110/RDTS reduced-data rule
is one such reason: an OP_RETURN above the 83-byte cap is rejected by the XBT
node. Two cautions:

- Bitcoin Core's own default `datacarriersize` is also 83 bytes, so a larger
  OP_RETURN is **non-standard** on BTC and will not relay without raising that
  policy. It is consensus-valid on BTC but not a reliable mempool-level
  differentiator by default.
- The clean, opt-in differentiator is on the XBT side (`SIGHASH_UNIFIED`). The
  BTC side has no equivalent wallet-level opt-in in this tree.

### What this means for the guard

The guard's ancestry rule is **conservative**: it refuses a shared UTXO even
when the XBT wallet would spend it with an opted-in signature. That is safe, but
it is stricter than the transaction-level invariant requires. It remains the
right default for the current funding path because:

- `fund.Fund` uses `sendtoaddress`, which signs and broadcasts in one step; the
  guard cannot inspect the signature or ask the other chain's mempool about the
  signed transaction before it is broadcast;
- the BTC leg's legacy signature has no equivalent protection, so a shared BTC
  UTXO is genuinely replayable unless a BTC-only rule is added;
- `-walletoldsigs` can turn the XBT protection off, and the guard cannot verify
  that option before signing.

The truly correct enforcement is transaction-level and comes after signing:

1. build the funding transaction with explicit coin control, not
   `sendtoaddress`;
2. sign the XBT inputs with `ALL|UNIFIED` (the XBT wallet does this by default);
3. before broadcast, ask the **other chain's mempool** to `testmempoolaccept`
   the signed transaction;
4. accept the funding only if the other chain rejects it. If the other chain
   accepts it, the transaction is valid on both and must not be broadcast.

For a shared XBT UTXO, step 3 should reject on Bitcoin Core with a script
signature-hash failure; that is the proof. For a BTC-native UTXO, the XBT node
rejects because the input does not exist. For a BTC shared UTXO with no
differentiator, both chains accept and the funding is refused. This replaces the
whole-wallet ancestry check with the actual transaction check and allows shared
XBT coins safely.

That path is not wired yet. Until it is, the conservative rejection stays.

## The enforcement

The `Guard` type in `pkg/native` implements the rule. `fund.Fund` calls it
before writing a funding intent, importing a watch-only descriptor, or
broadcasting.

It checks **every spendable coin in the signing wallet**, because
`sendtoaddress` chooses the inputs. A single shared coin blocks funding until it
is moved out of the wallet; that is deliberately conservative. For each coin:

1. **Confirmed.** An unconfirmed coin is refused. It could be replaced, or the
   other chain may not have seen it.
2. **Height.** A coin at or below the fork is refused. This catches every
   pre-fork coin, including one that is currently spent on the other chain.
3. **Coinbase.** A post-fork coinbase is native once mature (100 confirmations).
4. **Opposite mempool.** `getmempoolentry` on the other chain. A transaction
   enters a mempool only after that node has validated it; a low-fee transaction
   far back in the backlog is still valid there and disqualifies the coin.
5. **Opposite chain and UTXO set.** `getrawtransaction` (via txindex) and
   `gettxout` on the other chain. A confirmed transaction is valid there even if
   this particular output has been spent; an unspent output is definitely
   shared.
6. **Next block when not found.** If the other chain does not find the
   transaction, the guard waits once for that chain's next block and asks again.
   Only after that does it treat the absence as meaningful. The wait is bounded
   (default 20 minutes) and fails closed on timeout.
7. **Ancestry.** The creating transaction is native only if it is a post-fork
   coinbase, or spends at least one input that is itself native. The walk uses
   the funding wallet's transaction store and the node's transaction index. A
   transaction that cannot be fetched fails closed: without txindex a
   non-wallet ancestor cannot be proved.

### Wiring

The CLI sets two guards, one per leg:

- `NativeBlake` checks the BLAKE wallet against BTC,
- `NativeBTC` checks the BTC wallet against BLAKE.

`BLAKE_SWAP_XBT_FORK_HEIGHT` overrides the boundary. Mainnet defaults to 961631;
regtest and other networks default to 0, which disables the guard because those
chains share no pre-fork history. `BLAKE_SWAP_NATIVE_WAIT_SECONDS` bounds the
next-block wait.

### What was verified

- Unit tests (`pkg/native/guard_test.go`) cover:
  pre-fork coins; post-fork spends of pre-fork coins; post-fork coinbases;
  mempool hits; confirmed opposite-chain transactions; unspent opposite-chain
  outputs; mingled native/shared inputs; missing ancestry; an opposite chain
  that never advances; the fork-zero disable.
- `pkg/fund` proves a refusing guard stops the funding before an intent or
  broadcast.
- On the real rig, the guard listed 36,179 alice coins, asked the BTC node for
  `gettxout`, `getmempoolentry` and `getrawtransaction`, and refused a coin at
  height 35,220 when the configured fork was 44,000.
- The normal CLI flow still completes on regtest, where the fork height is zero
  and the guard is intentionally disabled.

## Node configuration

The guard asks the opposite chain three questions: mempool, confirmed chain and
UTXO set. The mempool question is the important one. If the node evicts a
low-fee shared transaction, that evidence disappears.

Both nodes should have:

```text
txindex=1          # confirmed getrawtransaction by txid (mempool needs no index)
persistmempool=1   # keep the mempool across restarts
```

The mempool size is not symmetric:

| node | `maxmempool` | reason |
|---|---:|---|
| Bitcoin Core (BTC) | 1024 MiB | a >500 MB backlog has been observed; the default 300 MiB evicts low-fee transactions the guard needs |
| BLAKE2b Knots (XBT) | 100 MiB | the fork's backlog is extremely rare; 100 MiB is ample and leaves memory for the chain and filters |

The local rig writes those values: 1 GiB for BTC, 100 MiB for BLAKE. The Start9
setup script in `../blake-swap-startos/scripts/setup-shared-chain` writes the
Core value and documents the Knots value.

## Remaining gaps

- **Client wallet.** The XBT client wallet (tinywallet) now signs
  `SIGHASH_UNIFIED` for `domain.Send` and PSBT signing when
  `Profile.UnifiedSighash()` is true (`Name == "blake"` and a scheduled fork).
  `pkg/localwallet` uses that for funding and for HTLC claim/refund PSBTs, so the
  client-side XBT spend is invalid on Bitcoin even from a shared post-fork coin.
  Its `Native` filter no longer excludes pre-fork coins when the profile is
  unified: the spend itself is invalid on Bitcoin, so the coin's ancestry does
  not decide safety. The **BTC** client wallet remains legacy — Bitcoin has no
  unified bit — so its `Native` filter still rejects pre-fork coins, and shared
  BTC coins remain unsafe there.
- **Browser wiring.** The browser money path is still not wired to
  `pkg/localwallet` (see the audit); the client-wallet signing change is in the
  shared tinywallet package, ready for that wiring. The CLI guard is wired into
  the node-wallet path, which is the path that currently moves money.
- **CLI conservatism.** The CLI guard still rejects shared coins on both legs
  even though the XBT client wallet now spends them safely. The chain-bound
  funding path for the CLI is the remaining piece.
- **Explicit coin control and the transaction-level check.** The guard checks
  the whole spendable wallet rather than the exact inputs the funding
  transaction will use. That is conservative and safe, but a wallet with many
  coins pays RPC cost, and a newly arrived shared coin could theoretically race
  the send. The next step is explicit input selection
  (`walletcreatefundedpsbt`/`fundrawtransaction` with `add_inputs=false`), a
  unified signature on XBT, and `testmempoolaccept` on the other chain before
  broadcast. That is what makes a shared XBT UTXO usable without ancestry.
- **XBT signing option.** Do not set `walletoldsigs=1` on an XBT node used for
  swaps. The default opted-in signature is the replay protection; the opt-out
  gives it up. The BTC node has no unified opt-in and must use native BTC coins
  or a BTC-only consensus rule.
- **Transaction index.** Confirmed non-wallet ancestors need `txindex=1`; the
  guard fails closed without it. The Start9 setup script keeps txindex opt-in
  (`--txindex`); the local rig enables it.
- **Opposite chain freshness.** The guard waits one block when a lookup is not
  found. One block is the chosen refresh; a node that is far behind will time
  out and fail closed rather than guess.
