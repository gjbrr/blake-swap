# CLI flow: every swap path, and the nostrino two-chain pull

`scripts/cli-flow` is the command-line proof that the swap engine works across
the scenarios an operator actually needs, not only the happy path.

```bash
make flow
# or one scenario at a time:
./scripts/cli-flow happy
./scripts/cli-flow refund
./scripts/cli-flow recovery
./scripts/cli-flow market
./scripts/cli-flow nostrino
```

`--workdir DIR` keeps the artifacts somewhere known, `--clean` removes them on
success, `--no-build` uses an already-built `bin/blake-swap-cli` (set
`BLAKE_SWAP_CLI` if it is elsewhere), and `--watch` enables the pre-funding
watch-only descriptor import.

The flow sets `BLAKE_SWAP_SKIP_WATCH_ONLY=1` by default. The pre-funding import
uses `ImportEverything` on regtest, so every new HTLC descriptor rescans the
whole chain (tens of seconds per funding once the rig has tens of thousands of
blocks). The signing path is unaffected; `make demo` keeps the watch import on,
and `--watch` exercises it here too.

## Scenarios

| Scenario | Coordination | What it proves |
|---|---|---|
| `happy` | file spool | offer, accept, both fundings, BTC claim, secret extraction from the BTC witness, BLAKE claim, completion |
| `refund` | file spool | both CLTV refunds, after mining each chain to the timeout recorded in the swap |
| `recovery` | file spool | every announcement lost; both fundings recovered by `sync-funding`, the BTC claim by `sync-settlement`, the secret extracted from the chain, the BLAKE claim recovered, completion |
| `market` | local Nostr relay | market offer → take → maker accept → match import → `receive-accept` → settlement to completion |
| `nostrino` | local relay + local two-chain gateway | `nostrino-probe` on both chains, then a full header/filter sync from both gateways with the client verifying every filter |

The chain is always the project's regtest rig (two real nodes, real scripts,
PSBTs and finalisation). `BLAKE_SWAP_AUTO_MINE=1` confirms funding and
settlement transactions; the refund scenario mines explicitly to the recorded
timeout heights.

Each scenario creates its own participants: separate state directories,
separate Nostr keys, and separate signing/watch wallets. No state, wallet or key
is shared between them.

## What the market scenario adds

After `bob accept-market-match`, the maker **must** run `receive-accept` to
learn the taker's BLAKE and BTC contract keys before funding. The market
documentation stops at match import; `cli-flow` includes the missing step. It
then runs the same funding and settlement commands as the happy path, over the
same local relay, so this is the real Nostr coordination path rather than the
file spool.

## What the nostrino scenario proves

The scenario starts, entirely on this machine:

1. **torly** on a free loopback port (the Nostr relay);
2. **nostrino-bridge** on the same relay, with one key serving two chains:
   - `btc=127.0.0.1:18444`,
   - `blake=127.0.0.1:19444`,
   using two generated regtest profiles (`btc` and `blake`, both regtest magic
   and genesis, no header-v2 fork because the local BLAKE node's fork is not
   active);
3. two `nostrino-probe` handshakes, one per chain;
4. two `nostrino-neutrino` syncs, one per chain, from genesis to the gateway's
   advertised tip, verifying the header chain, the filter-header chain and every
   compact filter.

The assertion is not "the process exited 0". It requires:

```text
tip_height > 0
filter_tip == tip_height
peer_tip == tip_height
```

The first run downloads the full local chains (roughly nine minutes for both on
this machine; the proven run took 3m36s for BTC and 5m47s for BLAKE); later runs
resume from the stores in `$workdir/nostrino/stores` and take seconds. `--clean`
removes them.

The two local nodes must have compact filters enabled. The bridge's `-check`
mode reports this directly:

```bash
nostrino-bridge -check -node 127.0.0.1:18444 -profile btc.json
# compact filters: true
```

A node without `blockfilterindex=1`/`peerblockfilters=1` cannot be a BIP157
gateway, and the scenario will fail at the probe or the first `getcfilters`.

## Live gateway diagnostics

`make nostrino-live` (or `scripts/nostrino-live-check`) checks a public gateway:
it probes both chains, requires `NODE_COMPACT_FILTERS` (0x40) on BTC, and runs
a bounded BLAKE checkpoint sync. It exits non-zero and names the failing layer
when the gateway cannot serve a chain.

The same client tools can check a public gateway, but the current public pair is
not a substitute for the local proof:

```bash
nostrino-probe -relay wss://swaprelay.smesh.lol \
  -gateway 8964ed8cae7cb41286f9dc56344154f9491eace55ad6a18d7fb025ac02ec18a7 \
  -chain btc -transport btc
```
reports `peer does not serve compact filters (services 0xc09)`: the BTC backend
does not advertise `NODE_COMPACT_FILTERS`, so it can answer a P2P handshake but
cannot serve BIP157 data.

The BLAKE side of that gateway does advertise compact filters (its handshake
succeeds), but a `nostrino-neutrino` run anchored at the profile's published
checkpoint (961631) adds zero headers while the gateway advertises tip 982759.
That means either the gateway's active BLAKE chain no longer contains the
published checkpoint, or the `getheaders` locator is being answered from a
different chain. It needs investigation on the gateway before it can be called
a working live source. The other public gateway (`1856...`) fails the BLAKE
handshake entirely.

This is exactly why the scenario uses a local gateway: it isolates the client,
the relay, the tunnel, the bridge and the node from a remote operator's
configuration. The full results are in
[`NOSTRINO_PULL.md`](NOSTRINO_PULL.md).

## Recovery semantics, as exercised

- `sync-funding` recovers a funding the counterparty never announced.
- `sync-settlement` recovers the **state** of a claim or refund from chain
  evidence, but it does not extract the secret. The taker must run
  `extract-secret` explicitly after the BTC claim is observed; the recovery
  scenario does that and then claims BLAKE.
- `next` may recommend `sync-settlement`; it is a state-recovery step, not a
  substitute for the secret extraction.

The audit records the proposed improvement (extract inside the settlement sync
or add it to the decision table); the flow does not depend on that change.

## Coverage boundary

The flow covers the operator paths: happy, both-leg refund, recovery from chain
evidence, the forward market direction (`blake-for-btc`) and the local two-chain
gateway pull. It does not replace the adversarial suites:

- reverse-direction market import and settlement,
- crash boundaries, concurrent processes, reorgs and replayed/tampered messages,
- mainnet fee, confirmation and mempool behavior.

Those live in `internal/rigsuites`, the `pkg/swap` unit tests and the Python
reference suites. The point of this flow is that a person can run the ordinary
paths end to end with one command and see the records and transactions, not that
it is a fuzzer.

## Artifacts

```
<workdir>/
  bin/                      built CLI, relay and nostrino tools
  happy/ refund/ recovery/ market/
    alice/ bob/             sealed records per participant
    logs/                   one log per command
    messages/               file spool, where used
  nostrino/
    btc.json blake.json     generated regtest profiles
    bridge.log torly.log
    stores/btc/ stores/blake/  verified headers, filter headers and filters
```

On failure the script prints the failing command and the tail of its log; the
workdir is kept by default so the records can be inspected.
