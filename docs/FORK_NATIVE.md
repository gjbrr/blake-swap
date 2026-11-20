# Fork-native UTXOs: the strict rule and what the code actually enforces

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
and can be replayed. Its outputs are shared, even though their confirming
height is above the fork.

The practical test for "valid on both" is the other chain's UTXO set:

```text
for every funding input:
    if other_chain.gettxout(txid, vout, include_mempool=true) != null:
        reject the funding
```

That catches pre-fork coins, post-fork transactions spending pre-fork coins,
unconfirmed incoming coins and mempool-mixed coins. It does not require an
ancestry walk, and it is the same rule stated from the other side.

## What the code does today

### 1. The CLI / node-wallet path: no check at all

The CLI builds `chain.Node` directly:

- `cmd/blake-swap-cli/main.go:2688` `nodeFromDatadir` returns a `chain.Node`.
- `pkg/fund/fund.go:231` funds with
  `node.Bind(opts.Wallet).SendToAddress(...)`.
- `pkg/chain/chain.go:1130` calls the node's `sendtoaddress`, which lets the
  node's wallet choose the inputs.

`sendtoaddress` does not expose the chosen inputs, and nothing in `fund.Fund`
asks the other chain whether those outpoints are unspent. The wallet may spend a
pre-fork coin, a post-fork transaction that spends pre-fork coins, or an
unconfirmed incoming coin. Nothing rejects it.

`pkg/chain/chain.go:680` `Unspent` also omits the `coinbase` field from
`listunspent`, so a caller could not check coinbase maturity or provenance even
if it wanted to.

### 2. The local wallet path: height only, and not wired

The intended local-wallet rule is documented in
`docs/WALLET_REPOINT.md:45-51`: "only the coinbases mined after [the fork], and
what spends them, are BLAKE", with `wallet.Profile.ForkHeight` and
`ErrNotNative`.

The implementation is narrower:

- `tinywallet/pkg/wallet/wallet.go:63-68`:

  ```go
  func (p Profile) Native(height uint32) bool {
      if p.ForkHeight == 0 || height == 0 {
          return true
      }
      return height > p.ForkHeight
  }
  ```

  It checks the coin's **confirming height**, not its creating transaction's
  inputs. A post-fork transaction spending a pre-fork coin has height >
  `ForkHeight` and is accepted.

- `tinywallet/pkg/domain/send.go:127-136` and
  `tinywallet/pkg/domain/domain.go:965-986` call `Native(coin.Height)` only.
  There is no transaction fetch and no input check.

- Unconfirmed coins (`height == 0`) are **native by construction** in that
  function. That is true for change the wallet created from native inputs, but
  false for an incoming unconfirmed payment that spends pre-fork coins.

- `tinywallet/pkg/wallet/wallet.go:104` uses `ForkHeightFrom(profile)`, which is
  zero unless the network profile has a checkpoint. The **BTC** mainnet profile
  has no checkpoint, so `ProfileFor("btc", "btc")` gets `ForkHeight = 0`, and
  `Native` returns true for every BTC coin, including pre-fork coins. The BLAKE
  profile gets 961631; the BTC side has no equivalent boundary.

- `tinywallet/pkg/utxo/utxo.go:32-52` has no `Coinbase` field, so the wallet
  cannot tell a coinbase from an ordinary output.

- `pkg/localwallet` is not imported by the worker or the CLI (see the audit);
  this path is not the one the proven CLI flow uses.

### 3. The funding transaction's inputs are never checked

`fund.Fund` verifies the destination address and amount after the send
(`LocatePaymentOutput`), and `contract.CheckFunding` verifies the HTLC output.
Neither looks at the inputs. A funding transaction whose inputs are all
pre-fork/dual-valid passes every check.

### 4. The regtest rig cannot catch it

The local chains have no fork in the wallet profiles: `ForkHeightFrom` returns
zero for the regtest profile, so every coin is native. The test suites prove
HTLC mechanics, not fork separation. A test that only funds from a post-fork
coinbase is not exercising the rejection path.

## Verdict

**The strict rule is correct. The current code does not enforce it.**

- CLI / node wallet: no fork, coinbase or cross-chain outpoint check.
- Local wallet: height-only, BTC `ForkHeight` is zero, unconfirmed coins are
  accepted, no `coinbase` flag, no cross-chain check, and the path is not
  wired.
- Funding verifies the output, not the inputs.

The claim that blake-swap "only exchanges UTXOs that are separate" is an
intention, not an invariant today. On regtest it is hidden because there is no
fork; on mainnet the CLI can spend a shared coin.

## What would make the claim true

1. **Explicit eligible inputs.** Do not use `sendtoaddress` for funding. Build
   the funding transaction with coin control: `listunspent` → filter → explicit
   inputs → `createrawtransaction`/`walletcreatefundedpsbt` →
   `walletprocesspsbt` → `finalizepsbt` → `sendrawtransaction`.
2. **Cross-chain outpoint check.** For every selected input, call the other
   chain's `gettxout(txid, vout, true)`. If it is non-null, the input is unspent
   on both chains; refuse. This is the direct test of the strict rule and
   includes the other chain's mempool.
3. **Coinbase/maturity check.** For a coinbase input, require its height >
   fork and the node's maturity rule (100 confirmations on Bitcoin/XBT).
   Add `Coinbase` and `Confirmations` to `chain.Unspent` and to the local
   wallet's `Coin`.
4. **Both legs.** Apply the check to the BLAKE leg and the BTC leg. The BTC
   profile needs the same fork boundary (961631), not zero.
5. **Local wallet.** Add an eligible-outpoint filter to `domain.Send` (or a
   callback that can ask the other chain), and stop treating every unconfirmed
   incoming coin as native unless its inputs are proven native.
6. **Test with a simulated fork.** A regtest chain pair with a fork height and
   four cases:
   - a pre-fork coin → reject;
   - a post-fork transaction spending the pre-fork coin → reject;
   - a post-fork coinbase → accept after maturity;
   - a transaction spending that coinbase (or mingling it with a pre-fork coin)
     → accept, because the outpoint is absent on the other chain.

   Assert the refusal happens **before** a signature or broadcast, and that the
   other chain's mempool is included in the check.

The cross-chain `gettxout` check is the smallest honest implementation of the
rule; the ancestry walk is the alternative when the other chain's node is not
available. Neither exists in the present tree.
