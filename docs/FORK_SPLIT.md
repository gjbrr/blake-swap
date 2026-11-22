# Splitting a coin across the fork

A split turns one pre-fork coin into two: the original stays spendable on Bitcoin,
and a fresh coin appears on the forked (BLAKE/XBT) chain, independent from the first.

## Why this exists

The BLAKE chain shares Bitcoin's history up to the fork height (`961640`). Every
UTXO that was confirmed at or below that height exists on **both** chains, with the
same outpoint, script and value. A normal `Send` refuses to spend such a coin —
on the BTC side because it is shared history, and spending shared history as fresh
Bitcoin is meaningless. The XBT side is different: its wallet signs
`SIGHASH_UNIFIED`, so a spend opts into the forked chain's signature rule and is
invalid on Bitcoin, which is what makes the two halves genuinely independent.

The split is the deliberate version of that spend: take a shared coin and spend it
on BLAKE to the BLAKE wallet. One coin becomes two — Bitcoin on one chain, XBT on
the other — which is how a tester funds both legs of a swap from a single deposit.

## How to use it

In the browser, on a network with a scheduled fork (mainnet):

1. **List split candidates** — the page shows every coin at or below the fork
   height. On regtest it says there is no shared history, which is correct: the
   rig's two chains diverge at genesis.
2. **Split to BLAKE** — pick the coin's outpoint, set a fee, and confirm. The
   wallet spends that outpoint on BLAKE to the next BLAKE receive address, signed
   `SIGHASH_UNIFIED`.

The BTC side is untouched: the original outpoint remains unspent there, so a
subsequent spend on Bitcoin is the second half of the split.

## Mechanics

- `tinywallet/pkg/domain.PreForkCoins` lists the shared coins; `Domain.Fork`
  spends one named outpoint's whole value (minus an explicit fee) to a BLAKE
  address. The build/sign/broadcast/bookkeeping tail is shared with `Send`
  through one `sendSigned` helper, so the two cannot drift.
- Only the forked chain can be split onto: a split onto BTC is refused, as is a
  post-fork coin, an unknown outpoint, or a network with no fork.
- The unit proof lives in the tinywallet repository (its domain fork test): it
  runs against a synthetic fork profile and checks the spend carries the
  `SIGHASH_UNIFIED` byte and leaves the source coin spent. The page proof (`scripts/verify-fork.py`) drives the control on the
  rig and asserts the forkless refusal; the actual split is exercised only where a
  fork is scheduled, i.e. against the live BLAKE chain.

The fee is explicit and defaults to 1000 sat; set it to a real estimate before
splitting on mainnet.
