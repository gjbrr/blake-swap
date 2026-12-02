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

## What it proves

A run on 2026-12-02 01:38 UTC drove one swap between two browser participants from a
listing to `COMPLETE` on both sides, and the flow exited zero:

```
01:33:12 maker did fund-blake   as Fund BLAKE   · 7f4c3773397f
01:36:23 taker did fund-btc     as Fund BTC     · 7f4c3773397f
01:38:04 maker did claim-btc    as Claim BTC    · 7f4c3773397f
01:38:23 taker did claim-blake  as Claim BLAKE  · 7f4c3773397f
01:38:45 maker did complete     as Complete     · 7f4c3773397f
01:38:45 taker did complete     as Complete     · 7f4c3773397f
01:38:45 swap: final maker=COMPLETE taker=COMPLETE
```

The maker's page at that moment shows the swap `7f4c3773397f`, badge `COMPLETE`, role
`alice`, next `none`, the timeline `OFFERED → BLAKE_FUNDED → BTC_FUNDED → SECRET_REVEALED →
BTC_CLAIMED → BLAKE_CLAIMED → COMPLETE`, both settlement transactions confirmed, and the
reconciliation's own sentence: "swap is COMPLETE and both confirmed claim branches remain
active".

Before that, in the same run: two vaults, two identities, two heads over both chains, both
wallets funded at the addresses their cards show, an offer published, taken, accepted, the
match imported, and the acceptance handshake that pins the HTLC keys on both sides.

The driver reads `data-next-action` from each page and presses the matching
`swap-action:<kind>` button; it mines a block after a broadcast, refreshes the wallet that
broadcast, and presses the coordination buttons (`accept-offer`, `receive-accept`,
`watch-htlc`, `sync-funding`, `sync-settlement`) when the recommendation is not an economic
step. That is the handshake and the observation the protocol expects a person to do, which
is why the flow does them and not the worker.

A run takes about forty minutes on this host because the relay answers a query in anything
from fifty milliseconds to most of a minute, and every market step reads several times.

## The knobs

`SWAP_SECONDS` bounds the swap drive (default 1800), `BALANCE_SECONDS` bounds the wait for a
funded balance (default 300). The timeout branch of that wait is exercised by running with
`BALANCE_SECONDS=1`, which fails with "timed out waiting for the funded balances"; the retry
branch is what every run does, since a first refresh usually reads the old tip.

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
