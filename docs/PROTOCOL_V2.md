# Protocol v2: expiring addressable messages, and a backend that only serves filters

Status: plan. Nothing in this document is implemented yet except where it names what already
exists in torly and in the filter cache.

## Why

Three problems, one cause each.

**Protocol messages are text notes.** Every market listing, take, cancellation, match and every
settlement message is a Nostr kind-1 event distinguished by `t` tags (`docs/WIRE_PROTOCOL.md`).
Any client on a relay's kind-1 firehose reads our swap traffic as posts, kind 1 cannot replace, so
a maker's edit appends a second offer and every reader reconciles by `created_at`, and the relay
policy has to discriminate by tag because kind 1 is shared with human notes.

**Nothing expires.** An offer from three weeks ago is still in every relay's store and in every
`#d` query. Settlement messages outlive the swap they describe by however long the relay keeps
them. The chain is the authority for settlement, and the local record is the authority for what
happened; the relay only ever needs the present state of a deal.

**The backend does work the relay can do.** A light client asked a gateway for one filter per
block over a tunnel. The relay can hold verified filters (`docs/FILTER_CACHE.md`, implemented and
running), so the tunnel's filter role is redundant and expensive: 1,504 requests against 14 for
the same range, measured.

## What this document decides

1. Message kinds become addressable kinds in `30340..30350`, one kind per message type.
2. Every message carries a NIP-40 `expiration` tag, and its value is derived from the deal, not
   from a constant.
3. The relay's policy stops being tag-based: one rule per kind, no tag predicates.
4. The Start9 backend keeps one job: serve compact filters to the sidecar. Everything the app
   needs beyond filters is either already on the relay or moves to the app server.
5. Compatibility with the live kind-1 build is a dual-read window, not a flag day.

## 1. Kinds

Addressable (NIP-33) means one slot per `(kind, pubkey, d)`, replaced by the newest `created_at`.
One kind per message type is what makes that slot model fit a deal: each type is a single fact,
and a second message of the same type is an update of it rather than a second event to reconcile.

`d` is the deal id, which today is already the market offer id and the settlement swap id: the
same twelve hex characters from the listing to the refund.

| message | kind | `d` | who publishes |
|---|---|---|---|
| market listing | 30340 | deal id | maker |
| market take | 30341 | deal id | taker |
| market cancel | 30342 | deal id | maker |
| market match | 30343 | deal id | maker |
| settlement offer | 30344 | deal id | Alice |
| accept | 30345 | deal id | Bob |
| blake-funded | 30346 | deal id | Alice |
| btc-funded | 30347 | deal id | Bob |
| btc-claimed | 30348 | deal id | Alice |
| blake-claimed | 30349 | deal id | Bob |
| btc-refunded | 30350 | deal id | Bob |

Two consequences that are the point of the change:

- A maker who republishes a listing replaces their own slot instead of appending. The market is a
  set of slots, not a log with a tie-break rule.
- A relay that receives two messages of the same kind and `d` from the same key keeps the newer
  and drops the older. the relay store already does this for addressable kinds, so there is
  nothing to build in the relay.

The `t` tags disappear. Relays are asked for kinds and `d`, which is an index lookup, instead of
for kind 1 and a topic string.

## 2. Expiry

Every message carries `["expiration", "<unix seconds>"]`. A relay must refuse an expired event at
ingest and remove it afterwards; torly does both (the relay refuses an expired event at
validation and its `PurgeExpired` sweeps on a ticker in the relay's db domain).

The value is derived from the deal, never from a constant:

| kind | expiration |
|---|---|
| 30340 market listing | the offer's own `expires_at`, which the maker sets when publishing; a listing that is not refreshed stops being advertised |
| 30341, 30342, 30343 market take, cancel, match | the deal's `btc_timeout` block time plus the refund margin |
| 30344, 30345 settlement offer, accept | the deal's first timeout, plus the margin |
| 30346, 30347 funded | the deal's last timeout, plus the margin |
| 30348, 30349 claimed | `created_at` plus the claim observation window |
| 30350 refunded | `created_at` plus the refund observation window |

Two rules that keep this honest:

- **Expiry is never longer than the deal can matter.** A settlement message that outlives its
  refund path is only a leak.
- **Expiry is never shorter than the counterparty's window to act.** The margin is the same
  `bob_recovery_seconds` and timeout windows the protocol already carries, so the arithmetic is
  done from the message, not guessed.

The market is the one place with a human constant: a listing expires when the maker says it does,
and the maker republishes to stay advertised. That is a deliberate property: a market whose dead
offers vanish needs no cancellation to be well formed, and a maker who stops republishing is
gone.

## 3. Relay policy

Today the swap relay's policy is nine rules, three of them kind 1 with `t` predicates to separate
market traffic from notes. After this change the policy is a kind list:

```json
{"version": 1, "default": "deny", "rules": [
  {"kinds": [30340], "rate": {"per_second": 2, "burst": 10}},
  {"kinds": [30341, 30342, 30343], "rate": {"per_second": 5, "burst": 20}},
  {"kinds": [30344, 30345, 30346, 30347, 30348, 30349, 30350],
   "rate": {"per_second": 5, "burst": 20}},
  {"kinds": [30333], "require_auth": true, "authors": ["<gateway>"]},
  {"kinds": [3050], "require_auth": true, "authors": ["<sidecar>"]}
]}
```

No tag predicates, no note traffic to distinguish from, and one sentence to read. The kinds the
policy protects by author, the gateway listing and the filter cache, stay protected.

## 4. What the client does differently

- **Publish** a message with its kind, `d`, `expiration`, and the content as today. No `t` tags.
- **Subscribe** by kind set and `d` for a deal, or by kind 30340 and `since` for the market.
- **Trust local state for history.** A deal's progress is in the local record and on the chain.
  The relay is the present, and an expired message is gone on purpose: a participant coming back
  after the deal's expiry resumes from its own record, not from a relay replay.
- **Keep the fallback.** A filter range the cache does not hold is still fetched from the node,
  exactly as `docs/FILTER_CACHE.md` describes. Nothing about the cache is trusted.

One behaviour has to change with the market: the app must republish its own listing before
`expires_at` or lose its place, and must stop treating its own past listings as available to edit
after expiry. A listing edited after its expiry is a new listing, which is correct.

## 5. The backend split

Today the Start9 package runs the engine and a Knots node for BLAKE, with an external Core RPC for
BTC. The web app runs a head that dials a gateway over a Nostr tunnel, and that gateway loads the
chain through public P2P peers, one `getcfilters` per block.

Target shape:

| component | before | after |
|---|---|---|
| Start9 node | chain data for the app through a gateway | RPC with `blockfilterindex=1`, read by the sidecar |
| Start9 package | engine, node, relay identity | node, sidecar, relay identity for publishing filters |
| filter cache sidecar | runs beside the relay on the rig host | runs beside the node, or beside the relay reading the node's RPC |
| relay | messages, gateway rendezvous | messages, filters, gateway rendezvous for what is left |
| gateway / tunnel | headers, filters, blocks, broadcast | headers, blocks, broadcast (no filters) |

The split is therefore a demotion, not a removal: filters leave the tunnel, and the tunnel keeps
the three things the relay does not carry. This is the honest reading of "the backend only
provides filters", and it is the only one that does not leave the browser with no way to fetch a
block it has matched.

The alternative, and the one to take if the app is to be hosted centrally rather than served to
browsers, is node mode: the app server owns one RPC connection per chain and the browser talks to
the app server. Then the tunnel disappears entirely and Start9 provides RPC and nothing else. That
is a larger change (the browser head becomes a server-mediated client) and it belongs in its own
plan, but it is the destination this split points at.

Requirements the sidecar places on the node, which Start9's package must meet:

- `blockfilterindex=1` and `peerblockfilters=1`, and the index synced. A node without the index
  answers `getblockfilter` with an empty result and the sidecar stops with a named error.
- RPC credentials that the sidecar can read: the cookie file is enough, and it is what the rig
  uses.
- The genesis check the sidecar already performs: pointing it at the wrong chain is refused before
  anything is published.
- A filter floor. The sidecar's default is the profile's checkpoint, which for the fork is
  961,631; a node that has pruned or rebuilt its index below the current coverage will publish a
  hole, and the sidecar's `-status` is the only place that shows it.

## 6. Migration

Start9 is live with the kind-1 build, so this is a two-sided rollout and cannot be a flag day.

1. **Dual read.** Both sides subscribe to the new kinds and to kind 1, and treat a message of
   either shape as the same fact. This is the only step that must ship on both sides before
   anything else changes.
2. **Dual write.** After both sides read, each side publishes its message twice: the new kind, and
   kind 1 while the other may still be on the old build. The new kind is authoritative when both
   are present.
3. **Cut over.** When both sides are known to be on a dual-write build, kind 1 is dropped from
   publishing. The relay policy's kind-1 market rules are removed at the same time, so a stale
   client's kind-1 message is refused rather than silently stored.
4. **History.** Existing kind-1 events stay until the relay's retention drops them or they are
   deleted. Nothing reads them after step 3.

Expiry is introduced in step 2, not step 1: a message that expires before the other side can read
its new kind is a message lost.

## 7. Tests

- Both shapes of a message decode to the same fact: a kind-1 event and its new-kind replacement
  produce the same parsed message for every type.
- A newer message of the same `(kind, pubkey, d)` replaces an older one in the relay, and the
  older is neither returned by a `#d` query nor kept in the store.
- An event whose `expiration` is in the past is refused at ingest with a named reason.
- An expired addressable event leaves its slot empty: after the purge, a `#d` query returns
  nothing rather than the expired event.
- The app publishes a listing, lets it expire, republishes, and the market view shows one listing,
  the newer.
- A settlement message that would expire before the deal's refund window is refused by the
  publisher, not silently published short.
- The filter cache path is unchanged: `nostrino-filtercheck` reports full coverage for a range the
  sidecar published, and a wallet scanning that range stores filters byte-identical to the node's.

## 8. Open questions

1. **Blocks and broadcast.** Does the tunnel keep them (the table above), or does the app move to
   node mode and drop the tunnel? The first is a smaller change and leaves a gateway in the
   deployment; the second is the destination and is a separate plan.
2. **Who publishes the listing refresh?** The app on a timer while it is open, or an operator
   action? A listing that silently expires because the app was closed is a market that empties
   when people stop looking at it, which may be exactly right or exactly wrong.
3. **The claim observation window.** Claims and refunds are on-chain facts; the message is a
   courtesy. How long does the courtesy need to live for a counterparty that is offline: an hour,
   a day, until the deal's timeout?
4. **Kind numbers.** 30340..30350 are clear of 30333 (gateway listing) and 3050 (filter cache).
   If Start9 wants a different block, the range is the only thing that changes.
