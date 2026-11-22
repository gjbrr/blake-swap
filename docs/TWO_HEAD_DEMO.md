# The two-head browser demo

One command brings up everything the swap needs: two regtest nodes, two
independent rendezvous relays, one chain-data gateway per node, and two browser
origins that each hold their own vault, their own seed and their own nostrino
store. Only the relays and the swap messages are shared.

```bash
make two-head
```

The script starts the regtest nodes if they are down, builds both wasm modules
and the server (incremental), starts or reuses the relays and gateways, writes
each origin's head config, and prints:

```
two heads running:
  Alice  http://127.0.0.1:8787/
  Bob    http://127.0.0.1:8788/
```

`./scripts/two-head-sim --no-build` skips the build when nothing changed.
Ctrl-C stops the two origins; the relays and gateways keep running for the next
start.

## What to do in the two panes

1. On each pane, set a passphrase and create the vault.
2. Press **Connect head**. The seed phrases and the two
   `nostr+chaindata://` URIs are prefilled from `rig/head-alice.json` and
   `rig/head-bob.json`, so the first run needs no typing. The first connect
   verifies headers for both chains and takes about a minute.
3. The two wallet cards fill with the head's own BTC and BLAKE addresses and
   balances. Fund Alice and Bob from the node wallets if you want coins:

   ```bash
   /home/mleku/s/bitcoin-core/bin/bitcoin-cli \
     -datadir=/home/mleku/.blake-swap-test/btc -rpcwallet=alice \
     sendtoaddress <alice BTC address> 0.01
   /home/mleku/s/bitcoin-blake2b/bin/bitcoin-cli \
     -datadir=/home/mleku/.blake-swap-test/blake -rpcwallet=alice \
     sendtoaddress <alice BLAKE address> 1
   ```

   then mine one block on each chain from the same wallets, and press
   **Refresh wallets** (the page also refreshes every 20 seconds).

## Backing up and moving a head

- **Vault backup** (Settings) holds the sealed records, the identity and the head
  wallet's coin table and scan position. Restoring it in a fresh browser gives
  that browser the coins without a rescan; the full rules are in
  `CHAIN_SNAPSHOTS.md`.
- **Chain snapshots** are per chain and public: *Back up the BTC chain* downloads
  `regtest-btc-<tip>.chain`, and another participant can restore it with *Restore
  a chain snapshot* to start at that tip instead of verifying 28k headers again.
- **Install** (Settings) turns the origin into an app. The installed app keeps one
  OPFS copy per chain and uses it when IndexedDB is empty. OPFS is still origin
  storage: the vault export is the copy that survives losing it.
- The chain snapshot card is also the fastest way to bring a fresh test browser
  up to the rig's tip: restore then Refresh wallets.

The demo fixture is **development only**. The product path is the one on the
page: create a new seed with **New seed**, or paste an existing phrase; either
way the seeds are sealed in the vault and reused on the next load. The fixture
exists so the two origins are deterministic for the automated proofs.

## Prove it, instead of clicking it

```bash
./scripts/verify-all.sh                    # every proof, in order
./scripts/verify-all.sh swap market        # named checks only
./scripts/verify-all.sh --list
```

| Check | What it proves |
|---|---|
| `heads` | two origins, two derived wallets each, funding seen through the gateway |
| `swap` | the whole direct-handshake swap, every step a page button |
| `persist` | the seeds come back from the sealed vault after a reload |
| `durable` | the wallet's coin table and scan position survive a reload |
| `refund` | both timelock branches, Bob BTC then Alice BLAKE |
| `market` | publish, take, accept the take, import the match, finish the swap |
| `reverse` | the btc-for-blake direction: maker reserves, taker creates the secret, both import and settle |
| `recovery` | a funded swap restored from a backup in a fresh browser |
| `provenance` | two chain heads, isolated UTXOs, each chain refuses the other's spend |
| `relay-failure` | one relay killed mid-swap, finished on the other |

Screenshots land in `rig/`. The proofs need both relays up; `verify-all.sh`
checks that before starting and fails with the command that would start them.

## Stopping

```bash
scripts/nostrino-two-head --stop    # relays and gateways
scripts/test-nodes stop             # the two regtest nodes
```

The vault is sealed in the browser profile, so stopping the servers does not
lose a swap. Opening the same origin again, unlocking and connecting the head
resumes from the durable wallet state and the records in the vault.
