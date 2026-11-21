# Two-head UI flow: todo spec

Status: in progress. The agent works autonomously through T1–T2 and stops at the
**two-pane UI assessment point**. T3 is the operator's UI work after seeing the
two panes.

## Goal

Prove the two-head flow programmatically, with the swap page and two separated
origins, then hand the operator two panes to assess and simplify.

- UI base: the existing swap page (`pkg/page`), with wallet cards added.
- Two wallets per page: BTC and XBT.
- Two separate origins, paned by the operator; four logical wallets.
- One tinywallet worker per page; one nostrino worker per chain per page; no
  supervisor layer.
- Demo seeds: fixed, labelled phrases per head for the simulation.
- Test first: T1 headless, then T2 browser, then T3 operator polish.

## Todo spec

| ID | status | depends | deliverable | acceptance |
|---|---|---|---|---|
| T0 | done | — | topology and decisions in `TWO_HEAD_SIM.md` | decisions locked |
| T1.1 | done | T0 | `localwallet.Node` satisfies the engine's `swap.Node`; assertion compiles | `var _ swap.Node = (*Node)(nil)` compiles |
| T1.2 | done | T1.1 | headless wallet chain adapter: tinywallet `domain` synced from the regtest node, 4 demo-seeded chain wallets | `TestHeadlessFourWallets` passes: two domains, four 1,000,000-sat wallets, one 200,000-sat send with change |
| T1.3 | done | T1.2 | T1 headless two-head test: offer, take, fund both legs, claim, complete | `TestTwoHeadLocalWalletExchange` passes: Alice `COMPLETE`, Bob `BLAKE_CLAIMED`, six coordination messages, no preimage in any of them |
| T1.4 | done | T1.1 | wallet API methods needed by the head worker, if missing (height, coins, address, send, derive, watch, raw tx, sign PSBT) | no method was missing: `LightChain` + `Direct` already cover them; the head adds only the chain view |
| T1.5 | done | T1.3, T1.4 | head worker: tinywallet domain + swap engine in one wasm worker; page channel contract | worker smoke test; engine runs against the domain |
| T2.1 | done | T1.5 | two origins, head config, demo-seed prefill, wallet cards (BTC/XBT per page) | `scripts/verify-heads.py` passes: both origins show the two derived addresses and the funding delta after a refresh |
| T2.2 | done | T2.1 | market view: live offer list, composer, take confirmation, my offers | a CLI taker and a browser maker complete the handshake; the accept form is exercised by the two-browser swap |
| T2.3 | done | T2.2 | swap detail: timeline, next action, funding, claim/refund, recovery, errors | the full exchange is clicked through on both pages; timeline reaches COMPLETE / BLAKE_CLAIMED |
| T2.4 | done | T2.3 | browser automation of two pages running the T1 scenario | `scripts/verify-swap.py` passes: create, publish, accept, both fundings, both claims, complete; screenshots saved |
| T2.5 | in progress | T2.4 | two-pane readiness: one-command harness, two URLs, demo instructions | both origins are up and the flow runs; the agent stops for the operator's UI/UX pass |
| T3 | operator | T2.5 | UI layout/workflow assessment and simplification | operator-driven |

## T1 headless scenario

Two heads, each with 4 logical wallets total across the heads:

- Head A seed: demo phrase A → BTC wallet A, XBT wallet A.
- Head B seed: demo phrase B → BTC wallet B, XBT wallet B.
- Both domains sync the regtest nodes; the four wallets are funded from the
  regtest faucet.
- Both engines run over `localwallet.Node` (chain reads from the regtest node
  for T1; the wallet from the tinywallet domain).
- A publishes: `0.100 BLAKE for 25,000 sats`.
- B lists it, takes it; both fund, claim and complete.
- Assertions: offer fields; take; both funding outpoints; both states reach
  `Complete`; final balances; no secret in the coordination payloads; a second
  run from restored state.

T1 drives the same worker/page command names the UI uses; it is the backend
proof for T2. If a light-reader method is missing, T1 may use the regtest node
RPC for that chain read; T1's goal is the wallet/engine/market flow.

## T2 browser scenario

Same flow, now through the swap page on two origins:

- `:8787` head A, `:8788` head B (separate IndexedDB).
- Demo seeds prefilled and labelled.
- Two wallet cards per page; four wallets funded.
- Market list, take confirmation, swap timeline and next action.
- A publishes; B sees and takes; both fund; both complete; reload/resume.
- Functional only: no visual polish before T3.

## Definition of done for the agent

1. T1.1–T1.5 complete; `go test ./...` relevant packages green.
2. T1.3 headless two-head test passes with the four demo wallets.
3. T2.1–T2.4 two-page functional flow passes in the browser automation.
4. T2.5 one command starts the nodes/relay/gateway/two pages and prints the two
   URLs and the demo steps.
5. The operator can pane the two pages and see an offer/take/exchange flow.
6. Then the agent stops; T3 is the operator's.

## Status log

- 2026-11-21: plan and decisions locked; todo spec created.
- T1.1: done. `localwallet.Node` already satisfies the engine's `swap.Node`;
  the assertion and the test are in place.
- T1.2: done. `TestHeadlessFourWallets` passes against the regtest rig: two
  tinywallet domains (BTC and XBT each), demo seeds distinct from the node
  wallets, four 1,000,000-sat wallets, and a 200,000-sat send with change.
- T1.3: done. The two engines run over `localwallet.Node`, publish and take an
  offer, fund BLAKE and BTC, claim BTC, extract the preimage from the BTC
  witness, claim BLAKE and reach COMPLETE / BLAKE_CLAIMED. The six coordination
  messages carry no preimage. The test also pinned the receiver-side work the
  head worker must do: watch the counterparty's contract before the first sync
  after its funding, then `SyncFunding`/`SyncSettlement` before each announce.
- T1.3 also required four local/fund fixes: `ImportDescriptor` now watches the
  contract's P2WSH output, `contract.Derive` carries the canonical descriptor on
  the local path, `SendToAddress` uses a 200-vbyte fee margin, and the regtest
  XBT profile signs legacy because the rig has no scheduled fork.
- T1.4: done. `localwallet.Chain` is the node surface the adapter reads
  through. `LightChain` implements it from the tinywallet domain and the
  nostrino chain client: blocks and transactions from the verified block
  reader, coins and sent transactions from the domain, a fixed regtest fee,
  and named refusals for the node-only raw/PSBT/mine calls. Its unit test
  proves the transaction, block, decode, mempool and coin reads without a
  node RPC. `nostrino/pkg/block` now keeps the raw transaction bytes.
- T1.5: next. Run the full T1.3 exchange with `LightChain` in place of the
  `*chain.Node`, then assemble the head worker (domain + engine + page
  channel) and the two origins for T2.

## Risks

- The tinywallet domain's regtest chain adapter for the headless test.
- The light chain reader for the swap engine once the node RPC is removed.
- The two-origin worker/page wiring and the demo seed prefill.
- The browser automation selectors if the page has no stable hooks; test IDs
  will be added without changing the workflow.

## T2.5 readiness: the two panes start and serve

Verified on the rig:

- `make wasm` rebuilt `web/page.wasm` and `web/worker.wasm`.
- `scripts/two-head-sim` started Alice on `:8787` and Bob on `:8788`.
- Each origin served its own injected label: `__BLAKE_SWAP_HEAD__ = "alice"`
  and `"bob"`.
- Both served the head chip, the market view and the new wallet-cards section.
- `page.js`, `page.wasm` and `worker.wasm` returned 200.
- The node proxy answered: `getblockcount` on `/rpc/btc` returned 26701.

The build gotcha: `make wasm` and `go build` need
`GOROOT=$HOME/.local/goroot` in the environment. Without it the toolchain
looks for stdlib under `/home/mleku/go/src` and fails on `sync`.

## Remaining before the two panes are semantically two heads

The worker still builds `engineDomain.btc/blake` from the RPC proxy
(`pkg/worker/engine.go:983`). The in-browser tinywallet/light-chain path proved
in T1.5 is not wired into the worker yet. Until it is, the panes are two
browser origins over the same node wallets, not two independent heads. That
wiring is the next piece of T2.1 and the gate for T2.4's relay/market/restore
run.

## Proven on 2026-11-21 (regtest)

The chain-data path is real in both places now:

- `TestTwoHeadNostrinoExchange` (native, `pkg/localwallet`) passes: two
  independent heads, four wallets, one relay, two gateways, full exchange to
  `COMPLETE` / `BLAKE_CLAIMED`. Every wallet read, broadcast and settlement
  witness came over the tunnel; JSON-RPC only funded the wallets and mined.
- `scripts/verify-heads.py` passes in two headless origins: each page creates
  its own vault, connects the injected head, shows the BTC and BLAKE addresses
  the demo seed derives, and after funding + `Refresh wallets` shows the delta
  (0.01 -> 0.02 BTC, 1 -> 2 BLAKE) on both pages.

Run it:

    scripts/test-nodes start          # the two regtest nodes
    scripts/nostrino-two-head         # two strfry relays + two gateways; prints the URIs
    scripts/two-head-sim              # Alice :8787, Bob :8788, head configs written
    python3 scripts/verify-heads.py   # optional: the headless-browser proof

The gateways keep the keys in `rig/gw-*/gateway.key`, so a restart prints the
same URI. `scripts/nostrino-two-head --stop` stops only the processes it
started. `make wasm server` rebuilds the two modules and the server.

Two fixes in nostrino were needed and are committed there: `SyncHeaders` now
treats every headers message as data (announcements used to be mistaken for
the getheaders answer, one block short), and `Client.Block` asks for
`MSG_WITNESS_BLOCK` (a plain block has no witness, so no settlement could be
classified).

Still open before T2.4/T2.5 are "done": the browser swap itself (offer, take,
fund, claim) is driven headlessly in Go, not through the page's buttons; the
two origins show the wallets and the chain, and the swap buttons still need
the click-through pass.

## T2 closed on 2026-11-21

`scripts/verify-swap.py` passed with both sides in the browser:

    Alice: OFFERED -> BLAKE_FUNDED -> BTC_FUNDED -> BTC_CLAIMED -> COMPLETE
    Bob:   OFFERED -> BLAKE_FUNDED -> BTC_FUNDED -> BTC_CLAIMED -> BLAKE_CLAIMED

Every step was a page action (`create`, `publish-offer`, `engine-accept-offer`,
`fund-blake`, `sync-funding`, `publish-blake-funded`, `receive-blake-funded`,
`watch-htlc`, `fund-btc`, `receive-btc-funded`, `claim-btc`,
`sync-settlement`, `publish-btc-claimed`, `receive-btc-claimed`,
`extract-secret`, `claim-blake`, `complete`). The only outside acts are mining
and clicking `Refresh wallets` after each mine; the two pages share only the
relay and the swap messages.

Screenshots: `rig/swap-alice.png`, `rig/swap-bob.png`.

Two more local-wallet fixes came out of it:

- `LightChain.TxOut` trusted the domain's coin table, which never prunes a
  spent coin, so a claimed HTLC still read as funded and Bob's `claim-blake`
  was never offered. It now asks the verified blocks whether a later
  transaction spends the outpoint.
- `fund.ImportWatchOnly` always created a node watch-only wallet; the local
  node refused, so `watch-htlc` did nothing. `fund.WatchImporter` lets a node
  whose own wallet holds the watch set import the descriptor directly.

## The point the operator takes over

The functional flow is complete in two panes. What is left is cosmetic and
workflow polish, not protocol:

- the head card (two seed fields, two 200-character gateway URIs) dominates the
  swap view and is not needed once the head is connected;
- the Actions card shows every action as a button, most disabled; the
  reconciliation already knows the one next action;
- balances have no unit, and the head status line duplicates the wallet cards;
- the ~75 s head build shows a generic busy line instead of header progress;
- after every mine the operator must press `Refresh wallets` before the next
  `sync-*` action;
- with no swap selected, six empty panels still take vertical space.

Those are the operator's to simplify; the engine and the two heads do not need
to change for them.

## Persistence and the running service

- The page asks for persistent origin storage (`navigator.storage.persist()`), on
  load and again from the vault create/unlock click, and the header shows what
  the browser answered: `storage persistent` or `storage evictable`. Chromium
  decides heuristically and may say evictable; Firefox may prompt. The vault
  export is still the only guaranteed backup, and the chip does not pretend
  otherwise.
- The two head seeds are sealed in the vault (`head.btc_phrase`,
  `head.blake_phrase`, the peers, network and hrp). `scripts/verify-persist.py`
  reloads the page, unlocks the vault, clears every head field and connects
  again: the same BTC address comes back, read from the sealed copy.
- `head.configure` also accepts empty seed/peer fields and falls back to those
  sealed values; `head.saved` says only whether they exist, never what they are.
- The worker runs a chain service: after the head is built it syncs both chains
  every 30 seconds for the life of the worker, so the tunnel stays alive and the
  next read sees the other head's blocks. The page re-reads the wallet cards and
  the selected swap every 20 seconds (`?autorefresh=0` turns it off).
- Still in memory, deliberately not solved here: the head's wallet coin table
  (`headPersistence`) and the swap engine's records (`enginestore.NewMemory()`).
  A reload restores the seed and the head, but the coin table starts at the new
  tip and the swap list is empty. Chain stores (headers and filters) are already
  IndexedDB and survive.
