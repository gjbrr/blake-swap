# Relay-side compact filter cache

Goal: make verified BIP157 compact filters available from the relay as Nostr events, so a
wallet can obtain them without a gateway, and keep the direct node route as the authority it
can be checked against.

Scope now that the headers are here too: one event per block header (kind 3051), one event per
batch of compact filters (kind 3050), and blocks on the sidecar's HTTP cache rather than in an
event, because a block is larger than the relay's event ceiling and is asked for far less often.
The gateway serves what the relay does not hold, which is the newest tip for a few seconds and any
height a reorg has changed.

Non-goals: letting any of it be trusted, and carrying a block in an event. The cache is an
accelerator whose output is verified by the client against data it already holds: a header by its
proof of work and its parent, a filter by the filter header chain, a block by the header it has
already accepted.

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

Measured 2026-12-01 with `scripts/filter-size-survey` against the two mainnet nodes on the rig
host: Bitcoin Core 30.3 at height 978,329 for `btc`, and Bitcoin Knots v29.4.3 with the BLAKE2b
hardfork at 984,346 for `blake`. Sizes are the byte length of `getblockfilter`'s `filter` field,
sampled every 500 blocks except where the step says 20.

| chain | range | step | n | min | median | mean | p95 | max |
|---|---|---|---|---|---|---|---|---|
| btc | 200,000..202,000 | 500 | 5 | 832 | 1,061 | 1,499 | 2,360 | 2,398 |
| btc | 500,000..502,500 | 500 | 6 | 20,750 | 27,667 | 27,226 | 30,925 | 31,609 |
| btc | 700,000..702,500 | 500 | 6 | 15,793 | 27,074 | 25,298 | 31,244 | 34,481 |
| btc | 900,000..902,500 | 500 | 6 | 7 | 20,084 | 19,147 | 31,280 | 32,847 |
| btc | 961,631..978,300 | 500 | 34 | 872 | 21,396 | 19,736 | 31,863 | 34,042 |
| btc | 968,329..978,329 | 20 | 501 | 4 | 19,876 | 19,164 | 35,817 | 39,956 |
| blake | 961,631..984,300 | 500 | 46 | 9 | 1,185 | 2,191 | 5,879 | 13,444 |
| blake | 974,346..984,346 | 20 | 501 | 12 | 2,132 | 2,562 | 6,024 | 11,419 |

The size steps up by an order of magnitude after 2015 and then stays flat: a modern block's filter
is around 20 KiB, the 95th percentile is 36 KiB, and the maximum over 10,000 sampled blocks is
40 KiB. The 7-byte and 4-byte samples are real: an empty block's filter holds one element, the
coinbase output script.

What the numbers decide:

- **Batch size is a byte budget, not a count.** An event body of 73,728 bytes (98,304 after
  base64) holds 3 to 5 `btc` filters at the tip and about 35 `blake` ones. A fixed count would
  either overflow the relay's 128 KiB ceiling on a busy block or waste nine tenths of the event
  on a block from 2012.
- **One event per 3.7 blocks at the `btc` tip**, so 10,000 blocks is about 2,700 events carrying
  192 MB of filters, 256 MB after base64. `blake` is 26 MB, 34 MB after base64, about 340 events.
  That is the storage a relay takes on, and it is the headline: the cache saves round trips, not
  bytes. The direct route downloads the same 192 MB, one block at a time.
- **Round trips are what it saves.** The peer route is one `getcfilters` per block: 10,000 round
  trips for 10,000 blocks, which through a tunnel at 100 ms each is 17 minutes of nothing but
  latency. The cache answers 100 blocks per REQ (the client's window), so the same range is 100
  requests, and the filters inside a response arrive as fast as the socket delivers them.
- **A backfill from the checkpoint is not a 40-second job.** 16,700 `btc` blocks is about 4,500
  events, which at 20 events/s of publish rate is nearly four minutes of publishing, over 33,000
  node RPCs to read the filters in the first place.

## 1. Wire format: `nostrino/pkg/cfevents`

One implementation of encode, decode and verify, used by both the sidecar and the client. A
second implementation of the same format is how the two ends drift.

```go
// Build one batch.
type Batch struct {
    Chain   string            // "btc", "xbt": the chain profile name
    From    uint32            // height of Filters[0]
    At      int64             // created_at: the last block's header time
    Hashes  []chainhash.Hash  // the filter hash each height commits to
    Filters [][]byte          // the filters, in height order
}

func (b *Batch) Add(hash chainhash.Hash, filter []byte) error
func (b *Batch) Encode() (nostr.Event, error)
func Decode(e *nostr.Event) (Batch, error)
func (b *Batch) Take(committed func(uint32) (chainhash.Hash, bool)) (map[uint32][]byte, error)
func Query(chain string, from, to uint32) nostr.Filter
```

Layout:

- kind 3050, a regular kind, clear of the kinds the market and the gateway use (30333,
  23194-23199). It cannot be addressable: a kind in 30000..39999 is stored under
  (kind, pubkey, d-tag), so every batch one producer published would replace the last one. The
  first real run did exactly that, publishing three batches and keeping the third, with the relay
  answering `replaced: a newer event was already stored` for the others.
- tags: `["c","btc"]` once, `["from","961631"]`, `["to","961634"]`, and `["h","961631"]` for
  every height in the batch.
- content: base64 of `[u32 count][per filter: u32 length][32-byte filter hash][bytes]`.
- body budget 73,728 bytes, which is 98,304 after base64 and leaves 32 KiB of the relay's 128 KiB
  event ceiling for the tags, id, pubkey and signature. `MaxBlocks` caps a batch at 200 heights so
  the tag list cannot outgrow that slack when the filters are tiny.

Two choices here were forced by how a relay actually matches, and both are worth stating because
the obvious design is unusable:

**Every height is tagged, and the tags are single letters.** A NIP-01 filter matches tag values
exactly and only for single-letter tag names, so a batch that named its first and last height
could only be found by asking for everything since the range's first block time and discarding
almost all of it: at mainnet sizes that is megabytes to answer a question about five blocks. With
a tag per height the client asks `{"#c":["btc"],"#h":["961631",...,"961634"]}` and a relay returns
exactly the batches that contain those blocks. `Query` builds that filter so the two ends cannot
disagree about it.

**The filter hash travels, not the filter header.** A filter header is `SHA256d(filter hash ||
previous filter header)`, so it carries no information the hash does not, and the hash is the
value the client already holds per height: it is what `filterheader` peels down to. The client
therefore compares like with like, and a batch is self-checking without a second lookup.

## 2. Sidecar: `nostrino/cmd/nostrino-filtercache`

One process, one node, one relay list.

- Inputs: `-node <rpc url>` (with `-cookie` or credentials in the URL), `-chain <profile>`,
  `-relay <url>` (repeatable), `-from <height>`, `-data <dir>` (progress and identity),
  `-poll` for the tip interval, `-once` for a single pass, `-status` for coverage.
- `-from` defaults to the profile's checkpoint, which is the lowest height a light client can
  verify. A chain with no checkpoint (Bitcoin has none: only the fork's history is pinned) starts
  at the node's tip on the first run, because publishing every filter since genesis is a different
  program and has not been sized.
- Loop: for each height past the watermark, `getblockhash` then `getblockfilter`, `Batch.Add`
  until it returns `ErrFull`, then `created_at` from `getblockheader` of the last block, encode,
  sign, publish, and record the watermark.
- Determinism: `created_at` is the last block's header time, so the same run rebuilds the same
  event ids. A restart cannot publish a duplicate, and a relay that already holds one answers
  `duplicate:` for the price of one frame.
- The outbox is the watermark. A batch that was built but not published is rebuilt from the node
  on the next pass, which costs a few RPCs and cannot diverge from what was published.
- Backpressure: publish is `Publish` (waiting for the relay's OK) with exponential backoff and
  `-attempts` tries, then a non-zero exit so a supervisor restarts it with the watermark unmoved.
  A rate limit resolves inside the backoff; a policy refusal does not, and the operator sees the
  relay's own words. The policy's 20/s with a burst of 100 is not the binding constraint at
  mainnet sizes: measured on the rig, 132 blocks went out as 50 batches in two seconds and 1,501
  blocks as 472 batches with no refusal, because reading 3,000 filters from the node costs more
  than publishing 472 events.
- Catch-up: after the backfill it polls the tip every `-poll`.
- It never reads from the cache, only from the node. A cache built from a cache would let one bad
  batch poison every client that trusts relays.

Deliverable: a binary that fills the relay for one chain, plus `-status` printing coverage
(lowest and highest published height, batches, last error).

## 3. Relay policy

One rule per relay, added to the swap relay policy on the forge and to the rig's copy:

```json
{"kinds": [3050], "require_auth": true, "authors": ["<sidecar pubkey>"],
 "rate": {"per_second": 20, "burst": 100}}
```

Auth on, because a filter cache that any key can write to is a cache any key can poison with
plausible-looking batches, and a client that falls back on a bad batch spends a round trip to
find out. Rate above the default because the point is a backfill.

The read side needs nothing: `TORLY_MAX_LIMIT=2000` per REQ and `TORLY_QUERY_PER_SEC=10` are
already enough, because a REQ now covers a hundred blocks rather than one event.

Status: the rule is in both relay policies. The rig relay has one for the test sidecar key, and
the public swap relay (torly-swap on the forge) has one for the production key
`19f98b264291a0aa694b96ec83e7e06396429545085f26017674549b167fd1a3`, added 2026-12-01 with
`per_second: 20, burst: 100`.

The sidecar runs on the host that holds the nodes, as two user units whose text is below, so the
deployment is copyable rather than described. Both use the same identity file, which is why one
key appears in one policy rule for both chains. The unit's `Restart=always` is the whole
supervision story: a node that is down, a relay that is unreachable and a chain that has not moved
are all cases where the process should be running and doing nothing, not cases where it should
be stopped.

```ini
# ~/.config/systemd/user/filtercache-btc.service
[Service]
Type=simple
ExecStart=%h/bin/nostrino-filtercache -chain btc -data %h/s/gjbrr/filtercache/prod-btc \
  -node http://127.0.0.1:8432 -cookie %h/.bitcoin-core/.cookie \
  -relay wss://swaprelay.smesh.lol
Restart=always
RestartSec=30
```

```ini
# ~/.config/systemd/user/filtercache-blake.service
[Service]
Type=simple
ExecStart=%h/bin/nostrino-filtercache -chain blake -key %h/s/gjbrr/filtercache/prod-btc/identity.key \
  -data %h/s/gjbrr/filtercache/prod-blake -node http://127.0.0.1:8332 \
  -cookie %h/.bitcoin/.cookie -relay wss://swaprelay.smesh.lol
Restart=always
RestartSec=30
```

Both also carry `Description=` and `After=network-online.target`, omitted here.

What that gives:

- `filtercache-btc`: the `btc` chain, node RPC on 8432, data in the `prod-btc` directory.
- `filtercache-blake`: the `xbt` chain, node RPC on 8332, the same identity, data in `prod-blake`.

That placement is the compromise the deployment forced: the forge has no filter-indexed node, and
a sidecar needs one, so the cache is built where the node is and published over the network. The
consequence is that the cache only advances while that host and its nodes are up. A gap is a
range the client fetches from the gateway exactly as before, so the failure is a slow scan and
never a wrong one. Moving the cache to the forge is a node decision, not a code one.

## 4. Client integration

The insertion point is inside `neutrino`, because that is where the store and the header chain
live. A source above neutrino would have to re-implement the verification.

```go
// Config gains one optional field.
type Config struct {
    ...
    FilterSource FilterSource
}

// FilterSource supplies compact filters from somewhere other than the peer.
type FilterSource func(ctx context.Context, from, to uint32) ([]Filters, error)

// Filters is one contiguous run of compact filters.
type Filters struct {
    From    uint32
    Filters [][]byte
}
```

In `SyncFilters`, per range: the source is asked for a window of heights, every filter it returns
is checked with the existing `DoubleHashH` against the stored `FilterHash`, and the contiguous run
from the current start is stored. The loop then re-cuts from the new start, so a
run that covers part of the range leaves a contiguous remainder for the peer. The direct route is
not removed and is not conditional: it fetches whatever the cache did not supply, which is also
how a cache is proven wrong.

The window is a byte budget with a height cap: the first window is 100 heights because nothing is
known yet, and after that the client aims at 2 MiB using the size of what it just received, capped
at 400 heights. A fixed count is wrong for one of the two chains, and the measurement says which:
5,014 fork blocks in 51 requests of about 213 KB each is 11.6 s of mostly latency, while the same
shape on Bitcoin is bandwidth-bound. With the budget both chains take 14 requests, 2.4 s for the
fork and 5.0 s for Bitcoin.

The peer is dialed on the first range the cache does not cover, not at the top of the call, so a
range the cache holds in full needs no gateway at all and a gateway lookup or connect failure
cannot fail a filter sync that did not need one. A wallet still needs the gateway for headers and
for the blocks a matched filter points at, which is where the tunnel belongs and where its cost
actually is: the cache removes the per-block filter requests, not the gateway.

`nostrino/pkg/filtercache` is the relay side of that interface: it asks the relay for the batches
covering the window with `cfevents.Query`, decodes them, and returns the runs in height order.
`pkg/worker/head_js.go` builds one per chain from the plan's relay, `jsws.Dial`, and
`chainProfileName`, and hands `cache.Filters` to `neutrino.Config`.

## 5. Order and dependencies

| step | depends on | unblocks |
|---|---|---|
| 0 measure filter sizes | a running filter-indexed node | batch size, storage estimate |
| 1 `nostrino/pkg/cfevents` | 0 | sidecar and client share one format |
| 2 sidecar (`nostrino/cmd/nostrino-filtercache`) | 1, 3 | a populated relay |
| 3 relay policy | 2's pubkey | sidecar can publish |
| 4 client | 0, 1, 2 | cache is used; direct route stays as fallback |

Step 4 is testable before step 2 exists, against a relay filled by a test fixture.

## 6. Tests

All of these exist and pass.

- `nostrino/pkg/cfevents`: round trip, including that the same batch encodes to the same event id twice; a
  corrupted filter is dropped by `Take` and the untouched ones kept; a batch from another chain is
  refused whole; a truncated body is refused; a body whose count disagrees with its tags is
  refused; `Query` matches the batches it was built for and no others; `Add` stops at the budget.
- `neutrino`: a run the source supplies is stored and advances the tip; a wrong filter stops the
  run at that height and the tip does not move past it; a run starting above the request stores
  nothing; several runs are consumed in order; an empty source and a failed source both leave the
  store untouched; the window is bounded and follows the filter size.
- `neutrino` against the repository's own BIP157 test node, over a socket: a source that answers
  every height with plausible wrong bytes is dropped whole and the peer's filters are stored, and
  a run that is correct for its first heights and wrong after them is stored up to the break with
  the peer serving the rest. These are the plan's "the wrong one is dropped and the peer supplies
  the right one, so the scan completes", which until now was argued from the peer path being
  unchanged rather than shown.
- `nostrino/pkg/filtercache`: stored runs come back in ascending order; the REQ names the chain and every
  height; another chain's batch is ignored; an undecodable event is skipped and the rest kept; an
  empty relay is a miss and not an error; the second relay is used when the first fails.
- `nostrino/cmd/nostrino-filtercache`: batches tile the range with no gap and no repeat; a restart
  publishes nothing already published; two runs over the same range produce identical ids; a
  batch stays inside the content cap.

The full client path was then run against the production relay, not a fixture: a store anchored
one block below height 976,831 with the filter hashes those filters commit to, the relay as the
filter source, and a dialer that refuses every connection.

First over one window: 100 filters in 660 ms, zero dials, every filter byte for byte the node's.

Then over the entire covered range, which is the scan a wallet actually performs:

```
node: 1504 btc filters 976831..978334, 27.89 MiB
SyncFilters: stored=1504 bytes=29241678 in 4.956s (5.63 MiB/s)
verify: matched=1504 missing=0 wrong=0 windows=14 dialed=0

node: 5014 xbt filters 979346..984359, 10.86 MiB
SyncFilters: stored=5014 bytes=11383170 in 2.381s (4.56 MiB/s)
verify: matched=5014 missing=0 wrong=0 windows=14 dialed=0
```

Fourteen requests where the gateway route needs 1,504 and 5,014. The fork's numbers are the ones
that justify the byte budget: the same scan took 51 requests and 11.6 s before the window followed
the filter size, because a hundred heights of a 2.5 KB filter is a small answer and the round trip
dominates. The cache turns a latency-bound operation into a bandwidth-bound one, which is the
whole argument for it, now measured rather than asserted.

Measured end to end on the rig, 2026-12-01:

- The sidecar published heights 978,200..978,331 (132 blocks) as 50 batches in 2 s, about
  3.2 MB of filters, with auth on and `-status` reporting `published_to: 978331, batches: 50`.
  That is 25 batches/s, inside the policy's 20/s with a burst of 100.
- A reader asked the relay for all 132 heights in one REQ with `cfevents.Query`, and got 54 runs
  holding 144 filters in 3.4 s: every one of the 132 was byte for byte what `getblockfilter`
  returns on the node, none missing and none wrong. That is the whole path: node, sidecar, relay
  tag index, client query, decode.
- A republished range leaves the previous partition in the relay when `-from` changes, so the
  same heights can appear in batches cut differently. Clients handle it (a run is taken from the
  height they need), and the relay keeps both; it is the cost of determinism per run rather than
  globally.
- The same run found the addressable-kind bug, which no unit test could have: the relay kept one
  batch out of three and refused the rest with `replaced`.

Not yet exercised end to end: a browser head reading a range back from the relay. That needs a
cache covering the head's whole scan window rather than twelve blocks, and it is the first thing
to do once a range is backfilled.

## 7. Failure modes

| failure | observable | behaviour |
|---|---|---|
| cache has no batch for a range | source returns nothing | peer fetches it, as today |
| cache serves a filter that does not verify | `DoubleHashH` mismatch | dropped, and the peer fetches from that height |
| cache serves another chain's batch | `Take` refuses on the first hash | nothing stored, peer fetches |
| relay refuses the REQ (rate limit, down) | subscribe error | logged, peer fetches the range |
| more events than the window names | queue is `neutrino.SourceMaxWindow * 3` | sized from the client's own window cap, with slack for a range published twice under different batch boundaries, which makes two events match one height. The relay drops rather than blocks when a queue fills, and a dropped event is a filter the peer serves instead |
| sidecar behind the node | coverage status | clients fall back for the gap |
| sidecar publishes a bad batch | its own node is the source, so this is a bug not an attack | clients reject it, nothing spreads |
| event exceeds 128 KiB | `Encode` refuses before signing | the sidecar exits with the batch size that did not fit |
| node is not the profile's chain | genesis mismatch at startup | refused before anything is published |
| the node closes an idle RPC connection | `getblockcount: ... EOF` | retried up to three times; a read has no effect to repeat. Running the sidecar as a service is what found this: it exited every sixty seconds until the retry went in |
| the relay's TLS handshake blackholes | no log line, no error, the process sits in a socket read | the dial is bounded at 30 s and one publish attempt at 90 s, so the attempt fails, is logged and is retried. Found the same way, by watching a service that had published 472 batches stop publishing with nothing in its log; a SIGQUIT stack showed it inside the handshake |

## 8. What this does not fix

Fetching a *block* for a matched filter is still one node request per match, and that was the
last failure before this plan: a block read timing out at 60 seconds through the tunnel. If
block availability matters, it is the next cache, and it needs the same measurement first.

## 9. Status after execution

What exists, where, and what it does:

| piece | location | state |
|---|---|---|
| measurements | section 0, `scripts/filter-size-survey` | done, both chains |
| wire format | `nostrino/pkg/cfevents` | done, 8 tests |
| sidecar | `nostrino/cmd/nostrino-filtercache` | done, 8 tests, `-status` reports coverage |
| relay source | `nostrino/pkg/filtercache` | done, 8 tests |
| client seam | `nostrino/pkg/neutrino` `Config.FilterSource` | done, 7 tests |
| head wiring | `pkg/worker/head_js.go` | done, builds under TinyGo |
| rig policy | rig relay policy file | done, verified by publishing |
| public policy | `/etc/torly/policy/swaprelay.json` on the forge | done, verified by publishing |
| coverage at 2026-12-01 | `btc` 976,831..978,331, `xbt` 979,346..984,354 | following the tip |

Deployed 2026-12-01: the running wasm was built from blake-swap `80197e7` and nostrino
`d4d2e52`, with TinyGo 0.43.0. `page.wasm` is 2,176,259 bytes and `worker.wasm` 10,413,592; both
later commits in either tree are documentation and tests and change neither module. The same two files are served from both
origins, `blake-swap.smesh.lol` and `swaprelay.smesh.lol`, so an operator cannot end up on one
build while reading the other; `sha256sum` both roots to confirm. The sizes are recorded rather
than the digests because the digests change with every rebuild, and a document that chases them is
a document that is wrong between builds.

The relay origin serves the application itself: `TORLY_STATIC_DIR=/var/www/swaprelay` in
`/etc/torly/swaprelay.env`, so the page, its worker, the relay it publishes to and the filter
cache it reads are one host and one origin. That is the deployment the cache was designed for and
the one to test on.

The worker carries the lazy peer dial, so a wallet whose range the cache covers in full never
opens a gateway session for the filters. The artifacts they replaced were 3,229,301 and
11,576,454 bytes, and a clean build of the commit they were served alongside produces 2,176,237
bytes, so those files did not correspond to any commit in the repository: about four thousand
symbols of code that is not in git were being served. Both new modules instantiate and start
under node against the loader before reaching their first host call, which is as far as a
non-browser can take them.

What is left:

- A first browser scan that reads from the cache. The roll-out is transparent by construction
  (the source is consulted before the peer and falls back to it), but "it works in the browser"
  is a claim that needs a browser.
- A node on the forge, if the cache should not depend on the host that has the nodes today.
- The same cache for blocks, which section 8 names and which needs the same measurement first.

## 10. How to see it working

Three independent places say whether the cache is being used, and they do not depend on each
other.

**What the relay holds.** The sidecar's own record, and a reader that asks the relay itself:

```bash
nostrino-filtercache -chain btc -data <data dir> -status
nostrino-filtercheck   -chain btc -relay wss://swaprelay.smesh.lol -from 976831 -to 978334
```

`start`, `published_to` and `batches` are the sidecar's view. If `published_to` is behind the
node's `getblockcount` by more than one poll interval, it is not reaching the node or the relay,
and the log line above it says which. `nostrino-filtercheck` is the other side of that: it asks
the relay what a client would ask and prints how many heights came back, in how many requests, at
what rate, and where the gaps are. Its answers today:

```
chain=btc relay=wss://swaprelay.smesh.lol asking for 976831..978334 (1504 heights)
covered 1504 of 1504 in 1 request(s), 27.89 MiB in 1.867s (14.94 MiB/s)

chain=btc relay=... asking for 970000..970100 (101 heights)
covered 0 of 101 in 1 request(s), 0.00 MiB in 404ms (0.00 MiB/s)
gaps: 101 height(s), first [970000 970001 970002 ...]
```

The one-request figure is the tool asking for the whole range at once; a wallet asks in windows
and takes fourteen for the same range, which is the difference between the relay's throughput and
the client's.

**What the client did.** In the app's worker console, once per hundred-block window:

```
filter cache: 29 batches holding 101 filters for 976831..976930
```

`no batch for X..Y` means that window is outside the coverage: below `start`, above
`published_to`, or on a relay that carries no cache for that chain. The gateway answers it, which
is the pre-cache behaviour and costs nothing but round trips.

**What crossed the wire.** The relay's access log records each WebSocket session's total bytes
when it closes, so a scan is visible from the server side. This prints every session from the
last hour that moved more than a megabyte:

```bash
python3 - <<'SNIP'
import json, time
now = time.time()
with open("/var/log/caddy/swaprelay.smesh.lol.log", "rb") as f:
    f.seek(0, 2); size = f.tell(); f.seek(max(0, size - 4_000_000))
    for line in f.read().splitlines():
        try:
            e = json.loads(line)
        except Exception:
            continue
        if now - (e.get("ts") or 0) < 3600 and (e.get("size") or 0) > 1_000_000:
            print(round(now - e["ts"]), e["request"]["remote_ip"], e.get("size"))
SNIP
```

A browser session that pulls tens of megabytes in seconds is a scan read from the cache. A
session that stays under a megabyte while a wallet syncs is a scan read from the gateway.

Expected numbers, from section 6: 1,504 blocks is sixteen requests and 28 MiB, about four and a
half seconds on a link that delivers six megabytes a second. The same range through the gateway
is 1,504 round trips.
