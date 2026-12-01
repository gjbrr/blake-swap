# End-to-end: the app against a regtest stack

One command sequence brings up two regtest nodes, a relay, a gateway, and a browser, and
drives the real client through the real UI. Nothing in the test reaches past the page into
Go code: a flow that passes through the UI is the only evidence the UI can do it.

## What runs

| service | what it is | port |
|---|---|---|
| `xbt` | the fork's regtest node, `blockfilterindex=1` | RPC 18843 on the host |
| `btc` | Bitcoin Core's regtest node, `blockfilterindex=1` | RPC 18844 on the host |
| `relay` | torly, carrying deal events, filter batches and the gateway's announcement, and serving the app | 13337 on the host |
| `gateway` | nostrino-bridge, one tunnel per chain, announced on the relay | 3340 internal |
| `playwright` | headless Chromium driving the app | none |

The nodes are the host's own builds, bind mounted: a from-source build of the fork inside a
container is a twenty minute image for a binary that already exists. Their image is Arch
because that is what they were linked against; the GLIBCXX they want is newer than Debian
ships. The relay and the gateway are static Go binaries and need nothing.

Both chains use Bitcoin's regtest parameters, which is correct: the fork changed the proof
of work, not the test network, so `regtest.json` serves both and `chain.ByName("regtest")`
resolves the same genesis on each side.

## Running it

```sh
# 1. the app the relay serves (built, not committed)
e2e/build-app.sh
export APP_DIR=$PWD/e2e/app   # the relay serves this; the default is <repo>/web

# 2. the chain
docker compose -f e2e/docker-compose.yml up -d --build xbt btc relay gateway
e2e/mine.sh                       # 110 blocks each, so there are filters to serve

# 3. the browser
docker compose -f e2e/docker-compose.yml --profile browser run --rm playwright
```

Paths are overridable by environment: `FORK_BITCOIND`, `CORE_BITCOIND`, `TORLY_BINARY`,
`NOSTRINO_BRIDGE`, `APP_DIR`. The defaults are the workstation these were developed on;
a different machine sets them.

`PROBE=1` dumps the page's inputs, buttons and markers to `e2e/artifacts/probe.json` and
exits. That mode exists because the page is the interface and its identifiers are the
contract.

## What it proves, and where it stands

The flow is two participants in two browser contexts: each creates a vault and an identity,
points the market at the relay, connects a head over both chains, is funded at the addresses
its own cards show, and then the two of them negotiate one swap. A driver reads
`data-next-action` from each page and presses the matching `swap-action:<kind>` button, so
the swap is advanced by the page's own recommendation rather than by a script's idea of the
protocol order.

Reached and verified in the run of 2026-12-01:

- both heads verify from the checkpoint and fill their cards with a receive address;
- both are funded at those addresses from the chains' own node wallets, and the cards show
  `0.5` on each chain;
- the maker publishes an offer, the taker finds it and takes it, and the maker accepts the
  take, which creates the swap and publishes the match;
- the copy control reports `copied`.

Also reached in the run of 2026-12-01 21:17: the taker imports the match and creates its
side of the swap (state OFFERED), and the driver starts on both pages.

Not yet reached: a funding, a claim, or a final state. Every run that got that far stopped
on a websocket *open* that never completes inside a Chromium worker, and gives up when its
ninety second dial budget expires:

```
nostr: publish dial ws://relay:3337 1m30.00140032s context deadline exceeded
```

The same socket opens in 2-5 ms from Node in the same container, DNS resolves in about a
millisecond, the relay answers sixty consecutive opens with no slow one, and the worker is
idle for the whole stall (no command, no chain pass, no mirror write in the log). So the
wall is the browser's own websocket path, not the relay's answers and not the client's
budget, and the next step is to count the worker's open sockets from the relay's side and
test Chromium's per-renderer limit.

Two failures found before that one were fixed: a maker whose head was one block behind the
tip built a swap whose window a peer refused (`SECURITY FAILURE: Bitcoin timeout does not
leave Bob's locally required BTC safety window`), and the Market screen never showed the
takes on the operator's own offer.

## What the run taught about the client

- A head that is one block stale cannot accept a trade. A swap's locktimes are absolute
  heights derived from the wallet's chain position, and the counterparty requires its full
  window from its own height, so a plan built one block early is refused. The market accept
  paths now sync both head chains first.
- The worker is one thread, and the head's background service shares it. A chain pass keeps
  the JavaScript event loop from delivering a websocket's open callback, which is how a
  market command failed with "could not query any configured relay" fifteen seconds after
  the same read worked. The worker's relay budgets are now 45 s for a read and 90 s for a
  connect, and the service skips a pass while a command is in flight.
- The Market screen never showed a take on the operator's own offer: the book read covers
  offers, cancellations and matches, and a take is none of those. `market.list` now reads the
  takes on this participant's open offers by their ids.

## Two traps worth knowing

- The relay serves `${APP_DIR:-<repo>/web}`, and `<repo>/web` holds wasm from earlier
  builds. A rebuild into `e2e/app` without setting `APP_DIR` leaves the test running the
  old client: the new `index.html` is served, so the page looks right, and the old
  `page.wasm` does the work. Compare `sha256sum` of the served `/page.wasm` with the build
  before believing a run. This happened once here and cost a run.
- The gateway's `/health` reports each node's tip as of its last check, not live, so it is
  not a way to wait for a block the test just mined. Wait on the rendered balance instead,
  which is what the wallet actually saw.
- Clearing the relay's volume also deletes the gateway's presence event. The gateway
  announces on its own five minute cycle, so either restart it or wait, or discovery finds
  nothing and the head step times out.

## Cleanup

```sh
docker compose -f e2e/docker-compose.yml down -v
```
## Cleanup

```sh
docker compose -f e2e/docker-compose.yml down -v
```
