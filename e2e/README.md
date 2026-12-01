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

## What it proves, and what it does not yet

Proven in one run of `playwright/flow.js` against this stack on 2026-12-01:

- the two nodes start, mine, and index compact filters;
- the gateway connects to both over P2P and announces itself on the relay with an expiring
  kind 30333 that names both chains and their tips;
- the relay carries that announcement and serves the app;
- the page boots: `body[data-hello-verified="true"]` is set, which means the worker started
  and answered;
- the vault is created, the participant identity generated, and the market pointed at the
  test relay;
- discovery finds the gateway through its announcement, and the page configures the head
  for `regtest` with both chains through the gateway it found;
- the wallet read that follows the configuration builds the head, verifies both chains
  from the checkpoint, and fills the two swap-view cards with a receive address and a zero
  balance. From the run: `bcrt1qq88egn4fp59jy9k07ja94adrlly0ewkyjjz0pg` for BTC and
  `bcrt1qettljq7sr99hyzw25ejzh6f6vl7g076xl2x664` for BLAKE;
- those two addresses, read out of the document as a person reads them, are funded from
  each chain's own node wallet over RPC, one block is mined on each chain, and after
  "Refresh wallets" the cards show `0.5` on both chains;
- the copy control beside each address reports `copied` after a click.

The assertion that a head verified its chains is `body[data-wallets-loaded="true"]`. The
page sets it only from a view the head produced, and that view cannot be produced unless
both chains were built and synced through their gateways; a node read reports that a wallet
exists and is not evidence of a chain. The older version of this file asserted the
configuration acknowledgement, which a head that never verified anything still writes.

## What it does not yet cover

The market and the swap: publishing an offer, taking it, the maker accepting the take and
publishing the match, the taker importing it, funding both sides of the HTLC, the claim and
the refund. `playwright/flow.js` stops once both head wallets are funded, which is the
precondition for all of it.

Every market action opens the one confirmation dialog (`#confirm-dialog`, button
`#confirm-ok`), and the rows carry the buttons: `Take` on an open offer, `Accept take` or
`Reserve swap and publish match` on a take, `Import match` or `Import offer` on a match.
The swap view's actions come from the reconciliation as `data-next-action` and the buttons
render with `data-uicmd="swap-action:<kind>"`, where the kinds are `fund-blake`, `fund-btc`,
`claim-btc`, `claim-blake`, `refund-btc`, `refund-blake`, `complete`, `wait`.

## Two traps worth knowing

- The relay serves `${APP_DIR:-<repo>/web}`, and `<repo>/web` holds wasm from earlier
  builds. A rebuild into `e2e/app` without setting `APP_DIR` leaves the test running the
  old client: the new `index.html` is served, so the page looks right, and the old
  `page.wasm` does the work. Compare `sha256sum` of the served `/page.wasm` with the build
  before believing a run. This happened once here and cost a run.
- The gateway's `/health` reports each node's tip as of its last check, not live, so it is
  not a way to wait for a block the test just mined. Wait on the rendered balance instead,
  which is what the wallet actually saw.

## Cleanup

```sh
docker compose -f e2e/docker-compose.yml down -v
```
