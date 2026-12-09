# Nostrino pull: both chains through the relay and gateway

This is the chain-data half of the CLI proof. It answers a narrower question
than "does the wallet work": can `nostrino` open a tunnel through a Nostr relay
to a gateway and pull **verified headers and compact filters for both chains**?

There are two levels:

| Level | Command | What it uses |
|---|---|---|
| deterministic, local | `scripts/cli-flow nostrino` (part of `make flow`) | orly (or a local torly checkout), `nostrino-gateway`, both local regtest nodes |
| live gateway diagnostic | `make nostrino-live` | the public relay and gateway, the published BLAKE profile |

## Local two-chain proof

The scenario starts everything on this machine:

1. a relay on a free loopback port: orly, or a local torly checkout.
2. `nostrino-bridge` on the same relay, one gateway key serving:
   - `btc=127.0.0.1:18444`,
   - `blake=127.0.0.1:19444`.
3. Two generated regtest profiles, both with regtest magic/genesis. The BLAKE
   profile has no header-v2 fork because the local BLAKE node has no fork height
   activated; its headers are Bitcoin-shaped for this chain.
4. `nostrino-probe` against both chain names (P2P handshake through the tunnel).
5. `nostrino-neutrino` against both chain names, from genesis to the gateway's
   advertised tip, verifying:
   - the header chain (PoW, linkage, difficulty),
   - the filter-header chain,
   - every compact filter against its committed filter hash.

The assertion is strict:

```text
tip_height > 0
filter_tip == tip_height
peer_tip == tip_height
```

### Result

Both local chains pass. The fresh `scripts/cli-flow all` run reported:

```text
btc:   tip 25668, filter_tip 25668, filter_bytes 142955, elapsed 3m36s
blake: tip 44432, filter_tip 44432, filter_bytes 222463, elapsed 5m47s
```

An earlier run downloaded about 26,000 BLAKE filters before a 5-minute timeout;
the resume finished the remaining 18,086, which is why the store is kept between
runs. A fresh run takes roughly nine minutes for both chains on this machine;
later runs resume from `$workdir/nostrino/stores` in seconds.

This is genuine gateway data, not a fixture: the bridge forwards the node's P2P
`getheaders`, `getcfheaders` and `getcfilters`, and the client rejects anything
that does not verify.

## Live gateway diagnostic

`make nostrino-live` is the same client against the public gateway. It is a
diagnostic, not the deterministic proof, and on the current public pair it
fails for three distinct reasons.

### 1. The BTC backend does not advertise compact filters

```text
nostrino-probe ... -chain btc
{"ok":true,...,"services":3081,...}      # 0xc09, no 0x40
```

`NODE_COMPACT_FILTERS` is `0x40`. The probe succeeds because it is only a P2P
handshake; the first real `getcfilters` then fails with `peer does not serve
compact filters`. The BTC node behind the gateway needs:

```text
blockfilterindex=1
peerblockfilters=1
```

and the gateway must be restarted (or the node reconnected) after those are set.
This is a gateway/node configuration issue, not a client issue.

### 2. The BLAKE checkpoint leads nowhere

The BLAKE side advertises filters (`services=0x10000c49`) and the probe
succeeds, but a sync anchored at the published checkpoint does not move:

```text
checkpoint height: 961631
gateway peer tip:   982761
tip after sync:     961631
headers_added:      0
filter_headers:     0
filters_added:      0
```

No error is reported; the gateway simply returns no headers that build on the
checkpoint. Either its active BLAKE chain no longer contains the published
checkpoint block, or `getheaders` is being answered from a different chain. The
local profile was verified against a direct peer when it was published; the
gateway's chain may have been rebuilt or re-forked since. This needs an operator
check on the gateway:

```bash
# on the gateway's node
bitcoin-cli getblockhash 961631
bitcoin-cli getblockheader <that hash>
```

and a fresh published checkpoint if the chain moved. The other public gateway
(`1856…`) fails the BLAKE handshake entirely.

### 3. Per-client session limits and ACK pressure

Under the monitor's load the gateway sometimes answers:

```text
tunnel: handshake: tunnel: closed by peer: client at session limit
```

The probe retries and usually gets through; the monitor and a person using the
same gateway compete for the same small per-client budget. Raise the gateway's
`-max-sessions-per-client` or give the monitor a separate key.

During the local full sync the client also logged, repeatedly:

```text
tunnel: tunnel: control queue full, dropped ack
```

The sync completed, but dropped ACKs are a stall risk on a slower link: the
sender can exhaust its credit window waiting for an ACK that was dropped. The
tunnel should apply backpressure to control frames rather than silently dropping
them, or treat a dropped ACK as a retransmit trigger. This did not fail the
current proof, but it is a robustness item, not a cosmetic log line.

## What this proves, and what it does not

Proven:

- relay discovery/tunnel, gateway forwarding, node P2P compact filters, and the
  client's independent header/filter verification for **both** local chains;
- a single gateway key serving two chain names;
- the exact `nostrino-probe` / `nostrino-neutrino` commands a wallet uses.

Not proven:

- that the current public gateways serve both chains — they do not, for the
  reasons above;
- that the browser turns this chain data into a settlement — `pkg/localwallet` is wired into
  the worker, and the fund/claim path through it has not been re-verified end to end;
- mainnet-scale sync time or storage; the local chains are 25k/44k blocks.

## Commands

```bash
# deterministic local proof, included in `make flow`
./scripts/cli-flow nostrino

# live gateway diagnostic (exits non-zero while a chain cannot be pulled)
make nostrino-live

# probe one chain by hand
nostrino-probe -relay wss://swaprelay.smesh.lol \
  -gateway 8964ed8cae7cb41286f9dc56344154f9491eace55ad6a18d7fb025ac02ec18a7 \
  -chain blake -transport btc
```

The local bridge can check a node directly before a full run:

```bash
nostrino-bridge -check -node 127.0.0.1:18444 -profile btc.json
# protocol: 70016
# services: 0xc49
# compact filters: true
```
