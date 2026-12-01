# Relay-side compact filter cache

Goal: make verified BIP157 compact filters available from the relay as Nostr events, so a
wallet can obtain them without a gateway, and keep the direct node route as the authority it
can be checked against.

Non-goals: caching blocks, caching headers, replacing the gateway for live tip data, or
letting the cache be trusted. The cache is an accelerator whose output is verified by the
client against data it already holds.

## Why this is safe

A filter's hash is committed by the filter header, and the filter header chain is committed by
the block headers, which the wallet verified itself. `pkg/neutrino/client.go:1023` already does
this check on every downloaded filter:

```go
filterHash := chainhash.DoubleHashH(cf.Filter)
if filterHash != expected { return ... }
```

So a cache that serves wrong bytes is detected, and one that withholds them costs a fallback
fetch. The relay's position is the same as the gateway's: it can deny service, not forge it.

## 0. Measure before sizing anything

Filter size sets the batch size, the event count, the storage estimate and the backfill time.
It has not been measured. One command on a filter-indexed node:

```bash
for h in $(seq 970000 100 984000); do
  hash=$(bitcoin-cli getblockhash $h)
  bitcoin-cli getblockfilter $hash | jq -r .filter | wc -c
done | sort -n | awk '{a[NR]=$1} END {print "n="NR, "median="a[int(NR/2)], "p95="a[int(NR*0.95)], "max="a[NR]}'
```

Divide by two for bytes (hex). Record mean, median, p95 and max for both chains, and the same
over an early range, because old blocks are small and tip blocks are not.

Deliverable: a table in this document. Everything in steps 1 to 4 depends on it.

## 1. Wire format: `nostrino/pkg/cfevents`

One implementation of encode, decode and verify, used by both the sidecar and the client. A
second implementation of the same format is how the two ends drift.

```go
// Event is one batch of filters, as published to a relay.
type Batch struct {
    Chain   string            // "btc", "blake": the chain profile name
    From    uint32            // first height in the batch
    BlockAt map[uint32]string // height -> block hash, hex, for the batch's first and last
    Filters [][]byte          // the filters, in height order
    Headers [][32]byte        // filter headers for the same heights
}

func Encode(batch Batch) (event.Event, error)
func Decode(e event.Event) (Batch, error)
func (b Batch) Verify(headers func(height uint32) ([32]byte, bool)) ([]Filter, error)
```

Layout:

- kind: one new kind, fixed as a constant in the package. 30334 is proposed; it must not
  collide with the kinds the market or the gateway already use (30333, 23194-23199).
- tags: `["chain","btc"]`, `["from","961631"]`, `["to","961731"]`, and
  `["h","<height>","<blockhash>"]` for the first and last height of the batch.
- content: a single base64 blob of `[u32 count][per filter: u32 length][32-byte header][bytes]`.
  Base64 because the event body is JSON and the relay caps it at `TORLY_MAX_EVENT_BYTES`.

The filter headers travel with the filters so a batch is self-checking for a client that holds
its own headers, and usable as a starting point for one that accepts a checkpoint.

## 2. Sidecar: `cmd/nostrino-filtercache`

One process, one node, one relay list.

- Inputs: `-node <rpc url>` (needs `blockfilterindex`), `-chain <name>`, `-relay <url>` (repeatable),
  `-key <hex>` for its identity, `-from <height>` (default: the chain profile's checkpoint),
  `-data <dir>` for progress and an outbox.
- Loop: for each height with a filter it has not published, `getblockfilter <hash>`, accumulate
  until the batch fills (batch size from step 0), publish, record the height as done.
- Determinism: `created_at` is the last block's header time, so the same batch always produces
  the same event id. A restart cannot publish a duplicate, and a relay that already holds the
  event answers `duplicate:` and costs nothing.
- Backpressure: publish rate is bounded by the relay policy. With 5/s burst 20 and 200 batches
  for 20,000 blocks, a backfill is about 40 seconds; unbounded batches, 66 minutes. Batch size
  is the knob.
- Catch-up: it follows the tip after the backfill, one batch per new block group.
- It never reads from the cache, only from the node. A cache built from a cache would let one
  bad batch poison every client that trusts relays.

Deliverable: a binary that fills the relay for one chain, plus `-status` printing coverage
(lowest and highest published height, count, last error).

## 3. Relay policy

One rule per relay, added to the swap relay policy on the forge and to the rig's copy:

```json
{"kinds": [30334], "require_auth": true, "authors": ["<sidecar pubkey>"],
 "rate": {"per_second": 20, "burst": 100}}
```

Auth on, because a filter cache that any key can write to is a cache any key can poison with
plausible-looking batches, and a client that falls back on a bad batch spends a round trip to
find out. Rate above the default because the point is a backfill.

The read side needs nothing: `TORLY_MAX_LIMIT=2000` per REQ and `TORLY_QUERY_PER_SEC=10` are
already enough for 200 events per 20,000 blocks.

## 4. Client integration

The insertion point is inside `neutrino`, because that is where the store and the header chain
live. A source above neutrino would have to re-implement the verification.

```go
// Config gains one optional field.
type Config struct {
    ...
    // FilterSource, when set, is asked for filters before the peer is. Anything it returns is
    // verified against the stored filter headers and dropped if it does not match; the rest is
    // fetched from the peer as it is now.
    FilterSource func(ctx context.Context, from, to uint32) ([][]byte, [][32]byte, error)
}
```

In `SyncFilters`, per range: if `FilterSource` is set, call it for the missing sub-ranges, verify
each returned filter with the existing `DoubleHashH` check, `store.PutFilter` the ones that pass,
count the rest as misses, then fetch the remainder from the peer as today. The direct route is
not removed and is not conditional: it fetches whatever the cache did not supply, which is also
how a cache is proven wrong.

The wasm wiring in `pkg/worker/head_js.go` supplies the source: dial the same relay the head
already uses, `relay.Subscribe` with the batch kind and a height range, decode with
`pkg/cfevents`, return the filters. `nostrino/pkg/relay` and `pkg/jsws` already do this in the
browser, so no new transport.

## 5. Order and dependencies

| step | depends on | unblocks |
|---|---|---|
| 0 measure filter sizes | a running filter-indexed node | batch size, storage estimate |
| 1 `pkg/cfevents` | 0 | sidecar and client share one format |
| 2 sidecar | 1, 3 | a populated relay |
| 3 relay policy | 2's pubkey | sidecar can publish |
| 4 client | 0, 1, 2 | cache is used; direct route stays as fallback |

Step 4 is testable before step 2 exists, against a relay filled by a test fixture.

## 6. Tests

- `pkg/cfevents`: round-trip encode/decode; a batch whose header does not match its filter is
  rejected by `Verify`; a batch with a truncated content blob is rejected.
- `neutrino.SyncFilters` with a `FilterSource` that returns a wrong filter: the wrong one is
  dropped and the peer supplies the right one, so the scan completes.
- The same with a source that returns nothing: behaviour identical to no source at all.
- Sidecar: two runs over the same range produce identical event ids.
- Sidecar: a range already published is skipped on restart.

## 7. Failure modes

| failure | observable | behaviour |
|---|---|---|
| cache has no batch for a range | source returns nothing | peer fetches it, as today |
| cache serves a filter that does not verify | `DoubleHashH` mismatch | dropped, counted, peer fetches it |
| relay refuses the REQ (rate limit) | subscribe error | logged, peer fetches the range |
| sidecar behind the node | coverage status | clients fall back for the gap |
| sidecar publishes a bad batch | its own node is the source, so this is a bug not an attack | clients reject it, nothing spreads |
| event exceeds 128 KiB | publish refused by the relay | batch size reduction (step 0) |
| relay down | dial error | direct route only, no action needed |

## 8. What this does not fix

Fetching a *block* for a matched filter is still one node request per match, and that was the
last failure before this plan: a block read timing out at 60 seconds through the tunnel. If
block availability matters, it is the next cache, and it needs the same measurement first.
