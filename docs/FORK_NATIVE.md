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

The strict statement is: **no UTXO that is valid on both chains may be a swap
candidate.**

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

- **Local wallet / browser.** The browser money path is not wired to
  `pkg/localwallet` (see the audit). The tinywallet `Native(height)` check used
  there is still height-only and treats every unconfirmed incoming coin as
  native. The new guard is wired into the CLI's node-wallet path, which is the
  path that currently moves money.
- **Explicit coin control.** The guard checks the whole spendable wallet rather
  than the exact inputs the funding transaction will use. That is conservative
  and safe, but a wallet with many coins pays RPC cost, and a newly arrived
  shared coin could theoretically race the send. The next step is explicit
  input selection (`walletcreatefundedpsbt`/`fundrawtransaction` with
  `add_inputs=false`) plus the same guard on the selected coins.
- **Transaction index.** Confirmed non-wallet ancestors need `txindex=1`; the
  guard fails closed without it. The Start9 setup script keeps txindex opt-in
  (`--txindex`); the local rig enables it.
- **Opposite chain freshness.** The guard waits one block when a lookup is not
  found. One block is the chosen refresh; a node that is far behind will time
  out and fail closed rather than guess.
