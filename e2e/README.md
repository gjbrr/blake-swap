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

Proven against this stack on 2026-12-01:

- the two nodes start, mine, and index filters;
- the gateway connects to both over P2P, announces itself on the relay with an expiring
  kind 30333 that lists both chains and their tips (`tips: {blake: 110, btc: 110}`);
- the relay carries the announcement and serves the app's files;
- the page boots: `body[data-hello-verified="true"]` is set, which means the worker started
  and answered;
- the vault is created, the participant identity generated, and the market pointed at the
  test relay;
- discovery finds the gateway through its expiring announcement, and the page configures
  the head for `regtest` with both chains, each through the gateway it found;
- the head is configured for both chains through the gateway it found, and starts verifying
  from the checkpoint: the log shows `head: headers btc at 110 (0 filters)` and the same for
  blake, in the run of 2026-12-01.

The assertion in the flow is on the configuration acknowledgement, which is what the page
writes when the head exists; the verification that follows is visible in the log and is
where a longer run would assert a wallet balance.

The flow stops there. The swap itself, from funding to claim and refund, is the next
section of `playwright/flow.js`: the page's identifiers are in `e2e/artifacts/probe.json`
and the buttons are named by what they do (`Fund BLAKE`, `Fund BTC`, `Claim BTC`, ...).

Two findings from building this, both real:

- the page configures the head itself once a gateway has been chosen, so a script that
  clicks "Connect head" races the command the page has already sent;
- `head.configure` hangs, visibly and silently, when the head has no seed: with the seed
  fields empty it never reaches `head: building`, and the page shows a veil rather than a
  refusal. The test now clicks "New seed" first, which is what a person would do, but the
  hang is worth a refusal in the app.

## Cleanup

```sh
docker compose -f e2e/docker-compose.yml down -v
```
