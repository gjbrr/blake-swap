# Two-head local simulation: implementation plan

## Goal

Two independent browser heads on one machine, each with its own seed, two chain
wallets and its own swap engine, connected to one relay and one nostrino
gateway, with both regtest full nodes behind the gateway. One head publishes an
offer; the other sees it in the market list, takes it, and the two heads complete
the exchange. The point is to exercise and polish the human-facing flow, not to
prove the protocol again.

## Topology

```text
 Alice origin :8787                       Bob origin :8788
 ┌──────────────────────────────┐         ┌──────────────────────────────┐
 │ head page                    │         │ head page                    │
 │  market / offer / swap views │         │  market / offer / swap views │
 │  wallet cards (BTC + XBT)    │         │  wallet cards (BTC + XBT)    │
 ├──────────────────────────────┤         ├──────────────────────────────┤
 │ head worker (wasm)           │         │ head worker (wasm)           │
 │  tinywallet domain           │         │  tinywallet domain           │
 │  swap engine + market/coord  │         │  swap engine + market/coord  │
 │  vault / swap store          │         │  vault / swap store          │
 ├──────────────────────────────┤         ├──────────────────────────────┤
 │ nostrino workers             │         │ nostrino workers             │
 │  BTC channel   XBT channel   │         │  BTC channel   XBT channel   │
 └──────────────┬───────────────┘         └──────────────┬───────────────┘
                │                                        │
                └──────────── relay :7777 ───────────────┘
                                   │
                        nostrino-bridge gateway
                          ├── BTC regtest  18443/18444
                          └── XBT regtest  19443/19444
```

### Counts

| thing | count | note |
|---|---:|---|
| web origins | 2 | separate origins give separate IndexedDB, so the two heads cannot share a vault by accident |
| head workers | 2 | one per origin; wallet + swap engine + market/coord |
| tinywallet workers | 2 | one per page; two chain profiles each |
| logical tinywallets | 4 | 2 seeds × {BTC, XBT}; one head worker holds both chain wallets per seed |
| nostrino chain workers | 4 | BTC and XBT per page; the gateway serves both |
| relays | 2 | one per chain (`ws://127.0.0.1:7777`, `:7778`), each carrying market, coordination and its gateway's chain data |
| gateways | 1 | `nostrino-bridge`, both nodes, both chains |
| regtest full nodes | 2 | the existing `scripts/test-nodes` rig |

There is **no multiplexing supervisor**. Each page follows the existing
nostrino/tinywallet stack: one tinywallet worker with a chain channel to each
chain's nostrino worker. Across the two pages that is two tinywallet workers and
four nostrino chain workers. The gateway serves both chains to all of them.

The four “tinywallets” are the four logical chain wallets: two seeds × {BTC,
XBT}. One tinywallet worker per page holds both chain profiles; the UI shows two
wallet cards per page. The pages are separate origins so the operator can pane
the two browser windows side by side without sharing a vault.

## Confirmed decisions

1. **UI base:** the existing swap page. The wallet cards are added to it; the
   market and swap views are the part that matters and they stay.
2. **Wallets per page:** two (BTC and XBT). Two separate origins, paned by the
   operator; four logical wallets in total.
3. **Nostrino:** no supervisor layer. One tinywallet worker per page with a
   chain channel to each chain's nostrino worker; four chain workers total.
4. **Seeds:** demo seeds for the simulation, fixed per head and clearly labelled.
   The production create/restore flow remains in the wallet cards; the demo path
   just prefills the phrase.
5. **Test first:** the automated two-head flow is proven before any UI polish.
   The human-facing shape is the operator's work after the test passes.

## What already exists

- `scripts/test-nodes` — the two regtest nodes.
- `scripts/cli-flow nostrino` — torly/relay + `nostrino-bridge` + both nodes + a
  real two-chain sync; the harness can lift this topology.
- `pkg/page` — the current swap page: Setup, Market, Swaps, Swap, Activity,
  Settings, Coordination, Diagnostics; the market and swap views already
  enumerate the protocol actions.
- `pkg/worker` — the browser engine domain; the same `Engine` the CLI drives.
- `pkg/market`, `pkg/marketops`, `pkg/coord`, `pkg/view`, `pkg/state`,
  `pkg/reconcile` — offer list, take, coordination, view/state classification.
- `pkg/localwallet` — the adapter surface from the swap engine to a local
  wallet; `Direct` answers the wallet half from the tinywallet `domain`;
  `Node` answers the chain half from a `chain.Node`.
- `tinywallet` — the wasm wallet worker, the `domain`, the nostrino chain-data
  channels, the wallet cards in `tinywallet/web`, and the swap form stub.
- `blake-swap/pkg/worker`’s market/swap commands and the CLI’s parity suite.

## The one critical integration

The swap engine’s `Node` is written against `*chain.Node`, the JSON-RPC full
node. The tinywallet `domain` is the client-side chain reader: heights, blocks,
filters, broadcasts, the wallet’s UTXO table and watched HTLCs. The head worker
must give the engine a node surface backed by the domain, not by RPC.

### 1. Head worker

A new wasm command, the head worker, imports:

- `tinywallet/pkg/domain` and `store` for the wallet and chain data,
- `blake-swap/pkg/worker` for the engine domain,
- `blake-swap/pkg/localwallet` for the wallet/chain adapter,
- `blake-swap/pkg/vault`, `store`, `market`, `coord` for the head’s state.

It starts one domain, adds the `btc` and `blake` profiles, and exposes:

- the existing tinywallet `api` frames for wallet cards, and
- the existing `proto` request/result frames for the swap UI.

The page owns the worker and the two nostrino worker ports; it transfers those
ports into the head worker at start, the same way `tinywallet.open` does today.

The alternative, keeping two separate workers and proxying wallet frames
through the page, adds a hop with no benefit. Run the engine in the same worker
as the domain.

### 2. Wallet/API bridge

`localwallet.Direct` already maps `Height`, `Coins`, `Address`, `Send`,
`Derive`, `Watch`, `RawTx`, `SignPSBT` onto the domain. The missing pieces are:

- a `chain.Reader` interface in `pkg/chain` with the engine’s chain reads:
  `Height`, `BlockHash`, `BlockTxs`, `RawTx`, `TxOut`, `ListUnspent`,
  `Broadcast`, `FeeRate` (and the optional mempool question);
- `chain.Node` continues to implement it for the CLI;
- a `lightReader` in the head worker implements it from the domain:
  - height from `Status`,
  - block and block transactions from the block store,
  - raw transaction from the block or the wallet’s send journal,
  - `TxOut` from the watched HTLC/UTXO table,
  - `ListUnspent` from the wallet,
  - `Broadcast` through the chain channel,
  - fee from a fixed regtest rate, later the fee API;
- `localwallet.Node` changes from `Chain *chain.Node` to the interface;
- `pkg/fund`, `pkg/contract`, `pkg/settle`, `pkg/swap`, and `pkg/worker` accept
  the interface.

The taker signature checks only need the confirmed funding transaction and its
block; the light reader can provide both. The old native guard’s `gettxout` and
`getmempoolentry` against the other chain are not on the active path; the
mempool probe remains an operator diagnostic.

### 3. Wallet API methods

The tinywallet API already has status/create/restore/unlock/lock/address/coins/
send/derive/watch/psbt pieces in the domain. Add only the methods the head
worker needs that are not exposed yet, and keep the frame format: method,
status, id, length-prefixed payload. Test each method in the tinywallet API package and
the tinywallet wasm command without a browser.

## The head UI

The swap page is the hard part; the plan is to keep the existing `pkg/page`
views and add one wallet view, rather than reimplement the protocol in
JavaScript.

### Navigation

`Wallets · Market · Swaps · Swap · Activity · Settings · Diagnostics`

### Screens

**Wallets.** Two cards per head: `bitcoin (BTC)` and `blakecoin (XBT)`. Each
card shows the seed state, balance, receive address, sync height, and lock
state. The head has one seed covering both chains. Actions: create a new seed,
restore, unlock, lock, next address, sync, **Fund from faucet** (dev only).
The seed is shown once and stored only in the sealed vault.

**Market.** A live list of offers:

```text
direction | amount | price/rate | maker | age | expiry | action
BLAKE→BTC | 0.100 BLAKE | 25,000 sats | npub… | 12s | 55m | Take
BTC→BLAKE | 30,000 sats | 0.120 BLAKE | npub… | 2m  | 40m | Take
```

A composer with direction, BLAKE amount, BTC sats, and the two timeout
durations; a confirmation that states exactly what the head gives and receives.
“My offers” shows the offer’s state and the cancel action. The list refreshes
from the relay; a manual Refresh is present but not required.

**Swaps.** The local swap records with state badges and the counterparty, and a
“Resume” action for the selected swap.

**Swap detail.** A single timeline with the protocol states:

```text
Offer published → Accepted → BLAKE funded → BTC funded →
Secret revealed → BTC claimed → BLAKE claimed → Complete
```

For the selected swap the page shows:

- the terms: direction, amounts, timeouts, both chain addresses, the contract
  address, the confirmations;
- the wallet balances and the chain heights;
- **the one next action** with a plain sentence: “Fund 0.100 BLAKE to this
  contract”, “Waiting for Bob to fund 25,000 sats”, “Claim 25,000 sats with the
  secret”;
- a secondary **Recovery plan** and **Refund** when the timelock is available;
- an inline, persistent error panel with the command, the node’s reason and the
  next safe action. No `alert()`.

**Activity.** A human-readable event log (offer seen, acceptance received,
funding confirmed, secret revealed) plus the raw command/JSON for diagnostics.

**Settings.** Relay URL and gateway URI per head, network (regtest/mainnet),
head label, vault backup/restore, reset.

**Diagnostics (dev).** Chain heights, filter tips, gateway session, worker
logs, raw swap JSON, mine/fund/reset controls.

### The rule for the UI logic

The page never decides a protocol step. It sends commands to the head worker and
renders the `pkg/view`/`pkg/state` answer, exactly as the CLI does. The
`engine.dashboard`, `engine.show`, `engine.reconcile`, `engine.next` and the
action commands are the only source of “what next”. The UI adds wording,
grouping, and confirmation; it does not add state transitions.

### Two heads, two origins

`cmd/server` is started twice:

```text
scripts/two-head-sim
  # XBT/BTC regtest nodes, one relay, one gateway
  # alice server :8787  ?head=alice
  # bob   server :8788  ?head=bob
```

Each origin has its own IndexedDB: separate vault, seed, Nostr identity, swap
records and wallet state. The head query only changes the label and the demo
copy; it must not select a seed or a role. The protocol role is derived from the
swap record, as in the CLI.

## The simulation harness

the two-head harness should be the one command:

1. `scripts/test-nodes start` (or reuse running nodes).
2. Start one `blake-swap-relay` on `:7777`.
3. Start one `nostrino-bridge` with `btc=127.0.0.1:18444` and
   `blake=127.0.0.1:19444`, the two profiles, the gateway data directory, and
   `-allow-command getdata,block,mempool,inv,tx`.
4. Start two `cmd/server` instances (`:8787`, `:8788`) serving the head page.
5. Print the two URLs, the gateway URI, the relay URL, and the demo steps.
6. Fund the four wallets from the regtest faucet once the head addresses exist
   (either a dev “Fund from faucet” button or a harness helper that reads the
   addresses from the page/worker API).
7. Optionally open two browser profiles (or print the two URLs for the
   operator to open in separate profiles).

The harness must not create the seeds silently: the operator creates a new seed
in each head, as in production. A `--demo-seeds` flag can prefill deterministic
regtest seeds for a scripted acceptance run, with a warning.

## Implementation phases

| phase | work | deliverable | estimate |
|---|---|---|---|
| P0 | prove the existing pieces: nodes, relay, gateway, one nostrino/tinywallet page, swap CLI | a one-head smoke test | 1–2 d |
| P1 | `chain.Reader`, `lightReader`, `localwallet.Node` interface, head worker, wallet API methods | the swap engine runs against the tinywallet domain; unit tests | 5–8 d |
| P2 | two origins, wallet cards, seed create/restore/unlock, sync, faucet funding, four wallets | two pages with two wallets each | 5–7 d |
| P3 | market view, live offer list, composer, take confirmation, my offers | one head can publish; the other sees and takes | 3–5 d |
| P4 | swap detail, timeline, next-action, funding, claim/refund, recovery, errors | the full exchange through the UI | 5–7 d |
| P5 | the two-head harness, docs, scripted acceptance, browser automation | one-command demo; a repeatable test | 2–3 d |
| P6 | polish: copy, empty/loading/error states, responsive, accessibility, diagnostics | the UI ready for a human demo | 5–8 d |

One developer, part-time: about four to six weeks. P1 and P4 are the risk; P6 is
the part the user actually judges.

## Acceptance

1. Head A creates a new seed, both wallets sync, both balances show the faucet
   funds.
2. Head A publishes `0.100 BLAKE for 25,000 sats`; head B’s market shows it
   within five seconds; the amounts, direction, maker and expiry are correct.
3. Head B takes it; both heads show the acceptance and the same swap terms.
4. Both fund their legs; the swap detail advances through the timeline; the
   confirmations and balances update; the secret never appears in the market or
   the coordination payloads before the claim.
5. Both heads reach `Complete`; the final balances match the terms minus fees.
6. Reload both pages, unlock, and the swap records resume from the vault.
7. Stop the gateway: both heads show “chain data unavailable”, not a wrong
   balance. Restart it and the sync resumes.
8. Stop the relay: both heads show “coordination paused”; restarting does not
   duplicate an offer or a take.
9. Let a leg time out: the refund action becomes available; both heads complete
   the refund path.
10. The four wallets remain distinct: Alice’s BTC and XBT are separate from
    Bob’s, and no head can spend the other’s coins.

A browser automation (Playwright or the page’s worker API) should drive 1–5 and
7–8; 6 and 9 can be a manual/rig script.

## Risks and decisions

**Light chain reads (highest risk).** The tinywallet domain has heights, blocks,
filters and the wallet’s UTXO table, but not an arbitrary node RPC. The engine’s
`TxOut`/`RawTx`/`BlockTxs` must come from the watched HTLC and the block store.
If a settlement path needs an arbitrary `gettxout`/`getmempoolentry`, the gateway
will need a small RPC service; the taker checks themselves do not.

**Wasm size and workers.** The head worker imports the tinywallet domain and the
swap engine; both are already wasm modules, but the combined binary needs a
size/build check. The page transfers two chain ports into the head worker.

**UI base.** The plan extends the existing `pkg/page` swap shell with a Wallets
view, because the market/swap views are the hard part and already exist. The
alternative is to extend the tinywallet page (which already has wallet cards and
a swap stub) with the market/swap views; that is more UI work but keeps the
wallet-native feel. Recommend the `pkg/page` shell and reuse the tinywallet card
markup/styles.

**Wallet count.** Two head workers with two chain profiles = four logical
wallets. If you want four worker instances, the head worker routes each chain to
its own wallet worker; the UI count is unchanged.

**Nostrino count.** Two per-head supervisors, four chain workers. If you want
exactly two processes, add a supervisor that owns both chain channels; the
gateway side is unchanged.

**Seeds.** New seed per head is the production path. The harness may offer a
`--demo-seeds` path for repeatable tests; it must be clearly labelled.

**Regtest signature rules.** On regtest the XBT fork is not scheduled, so the
wallets sign legacy and the taker checks are off. The UI must label the network
and must not imply the mainnet `0x21` protection is active in the demo. A mainnet
profile switch is a later phase.

## Next step: T1

T1 is a headless two-head test, not a browser test:

1. Two `tinywallet` domains, one per head, each with `btc` and `blake` profiles;
   the demo phrases are fixed and labelled.
2. The four chain wallets are funded from the regtest faucet; the domain scans
   the regtest blocks; the four balances are visible through the wallet API.
3. Two swap engines use `localwallet.Node` over those domains; the chain reads
   go through the `chain.Reader`/`lightReader` adapter; the relay is the local
   one.
4. Head A publishes `0.100 BLAKE for 25,000 sats`; head B lists it, takes it;
   both fund, claim and complete.
5. Assertions: the offer fields, the take, the funding outpoints, both states
   reaching `Complete`, the final balances, no secret in the coordination
   payloads, and a second run from restored state.

T1 drives the same page/worker command names the UI will use, so passing it
proves the backend of the two-head UI. T2 then puts the same scenario behind the
two swap pages and a browser test. T3 is the polish, after T1 and T2 pass.

The chain reads in T1 may still use the regtest node RPC where the light reader
does not yet expose a method; the goal of T1 is the wallet/engine/market flow,
not a claim that the node RPC is gone.
