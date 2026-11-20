# Local swap demo

`make demo` runs a complete BTC ↔ BLAKE swap between two participants on this
machine, using the project's own regtest rig. It exists for one purpose: to
exercise the real swap engine quickly after a change, without a live public
chain, a public relay, or the nostrino gateway.

```bash
make demo
# or, with options:
./scripts/demo-swap --workdir /tmp/my-swap-demo --blake 0.001 --sats 25000
```

The script prints each stage, the swap id, the final states and the directory
holding every artifact. It exits non-zero if any command fails or if the final
records are not `COMPLETE` (Alice) and `BLAKE_CLAIMED` (Bob).

## What is faked, and what is not

| Layer | In this demo | Why |
|---|---|---|
| Chain | two local regtest nodes | deterministic, no live sync, but real Bitcoin scripts, PSBTs, CLTV/CSV and node finalisation |
| Coordination | `BLAKE_SWAP_TRANSPORT=file` spool | no relay, no internet; the protocol messages are the real ones |
| Wallet | the rig's node wallets (`alice`, `bob`, watch-only pairs) | the CLI's normal wallet path; not the browser/localwallet path |
| Swap engine | **real** | the same `pkg/swap` engine the CLI and browser use |
| HTLCs, fees, claims, refund conditions | **real** | transactions are built, signed, broadcast and confirmed on regtest |
| nostrino / gateway | **not used** | the swap CLI does not read chain data through nostrino today |

The demo therefore proves the swap mechanics (state machine, role gating,
HTLC funding/claim/refund construction, message flow, secret ordering,
persistence) but not the browser's local-wallet path, a public relay, a real
network reorg, or nostrino sync. Those have their own gates; see
[`AUDIT_2026-11-20.md`](AUDIT_2026-11-20.md) and
[`GO_VERIFICATION.md`](GO_VERIFICATION.md). For refunds, recovery, the market
and the two-chain nostrino gateway pull, use
[`CLI_FLOW.md`](CLI_FLOW.md) (`make flow`).

## Requirements

- the regtest rig: `scripts/test-nodes start` (the demo starts it if needed);
- the Go CLI sources (the script builds `blake-swap-cli` into the workdir);
- nothing else: no `.venv`, no public relay, no browser, no nostrino.

The first run creates and funds the `alice`, `bob`, `alice-watch` and
`bob-watch` wallets on both nodes. The BLAKE side is funded from the rig's
`rig` wallet; the script refuses to invent funds if that wallet is empty.

## What it does

1. Starts the rig if it is not already answering, and waits for wallet
   rescanning to finish.
2. Creates the two participants: separate state directories, separate Nostr
   keys, separate signing wallets.
3. Runs the protocol in the same order as the reference happy path:
   - Alice: `new`, `publish-offer`
   - Bob: `accept-offer --expected-alice-pub`, Alice: `receive-accept`
   - Alice: `fund-blake`, `publish-blake-funded`, Bob: `receive-blake-funded`
   - Bob: `fund-btc`, `publish-btc-funded`, Alice: `receive-btc-funded`
   - Alice: `claim-btc`, `publish-btc-claimed`, Bob: `receive-btc-claimed`
   - Bob: `extract-secret` (from the confirmed Bitcoin witness)
   - Bob: `claim-blake`, `publish-blake-claimed`, Alice: `receive-blake-claimed`
   - Alice: `complete`
4. Asserts the final states and prints where every log and record lives.

`BLAKE_SWAP_AUTO_MINE=1` is set, so the regtest nodes mine the confirming
blocks as the engine broadcasts. There is no manual mining step.

## Artifacts

The workdir contains:

```
<workdir>/
  alice.env  bob.env        # sourceable participant environments
  alice.key  bob.key        # the two Nostr identities (mode 0600)
  alice/ bob/               # sealed swap records, one JSON per swap
  messages/                 # the file coordination spool
  logs/                     # one log per command, numbered in order
  blake-swap-cli            # the binary the demo built
```

Inspect a finished swap:

```bash
source /tmp/blake-swap-demo-*/alice.env
"$BLAKE_SWAP_CLI" show <swap-id>
"$BLAKE_SWAP_CLI" dashboard
```

`alice.env` and `bob.env` point at the same spool but different state
directories and wallets; do not merge them. The spool is the fake relay.

## Options

```
--workdir DIR     keep/reuse a specific directory (default: mktemp -d)
--keep            keep the workdir on success (default)
--clean           remove the workdir on exit
--no-build        use bin/blake-swap-cli instead of building
--blake AMOUNT    BLAKE amount (default 0.001)
--sats SATS       BTC amount in satoshis (default 25000)
```

## Troubleshooting

- **`no CLI`**: rerun without `--no-build`, or run `go build -o bin/blake-swap-cli ./cmd/blake-swap-cli`.
- **BLAKE funding hangs or fails**: a newly loaded wallet may be rescanning.
  The script waits up to 60 seconds per wallet; `scripts/test-nodes reset`
  gives a clean rig if the datadir has accumulated test wallets.
- **A watch-only import warns "Wallet is currently rescanning"**: the swap can
  continue, but the HTLC is not recorded in the watch-only wallet. This is a
  known papercut recorded in the audit; the demo waits for rescanning before
  starting to avoid it.
- **The rig's `rig` wallet has no BLAKE**: the BLAKE chain's issuance is finite
  on a fresh chain. Recreate the rig (`scripts/test-nodes reset` then
  `scripts/test-nodes start`) rather than sending from an empty wallet.

## What this does not do

- It does not run the refund path. The rig suites (the `internal/rigsuites` suite)
  cover both-leg refunds, crash windows, reorgs and recovery.
- It does not use the browser, the node proxy, the local wallet or nostrino.
  The browser money path is currently blocked by the finding in the audit:
  the wasm build refuses node-wallet RPC and `pkg/localwallet` is not wired in.
- It is not a market demo: no offer/take/match negotiation. `docs/WEB_CLIENT.md`
  and the browser check cover the market; a local market demo is future work.
