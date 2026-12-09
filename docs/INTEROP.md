# Interoperability: what a second client has to implement

Status: specification of the surface, and an honest list of what is not yet specified
tightly enough to promise a third client works.

The question this answers is "can Connor's client and ours trade with each other". The
answer is yes if both implement the same five layers below, and the only way to know is a
shared set of test vectors rather than a reading of the prose. Section 6 is that gap.

## 1. The layers a client must agree on

| layer | where it is specified | how a disagreement fails |
|---|---|---|
| Nostr envelope: kinds, `d`, `expiration`, tags | `docs/PROTOCOL_V2.md` | the event is not found, or is found and refused as a different type |
| Message schema: fields, JSON canonical form, unknown-field refusal | this document, section 2, and `nostrino`/`blake-swap` `pkg/wire` | a message is refused as malformed rather than acted on |
| Timeout arithmetic (`timeout_policy_version` 1.5) | `docs/PROTOCOL.md`, `pkg/timeout` | the offer is refused, before any secret exists |
| HTLC construction: script bytes, sighash, claim and refund transactions | `docs/FORK_NATIVE.md`, `pkg/contract`, `pkg/swap/unified.go` | funding is refused as not the contract, or worse, a claim is unspendable |
| Acceptance rules: who may send what, when | `docs/PROTOCOL.md`, `pkg/state` | a message is refused at the stage it arrives in |

The first three are cheap to match and cheap to test: they are bytes on a relay. The fourth
is where money is lost if two clients disagree, because a contract one side can spend and
the other cannot is a contract with one participant.

## 2. Settlement messages

Every message is a JSON object with `type` and `swap_id` and **no unknown fields**. A decoder
that tolerates an unknown field would accept a message that means something in a later
version, which is why both implementations refuse one instead.

| type | fields besides `type` and `swap_id` |
|---|---|
| `offer` | blake_alice_pub, blake_amount, blake_timeout, blake_timeout_window_seconds, bob_recovery_seconds, btc_alice_pub, btc_sats, btc_timeout, btc_timeout_window_seconds, created_at, secret_hash, timeout_policy_version |
| `accept` | blake_bob_pub, btc_bob_pub, secret_hash |
| `blake-funded` | blake_amount, blake_funding_txid, blake_funding_vout, blake_timeout, secret_hash |
| `btc-funded` | btc_funding_txid, btc_funding_vout, btc_sats, btc_timeout, secret_hash |
| `btc-claimed` | btc_claim_blockhash, btc_claim_txid, secret_hash |
| `blake-claimed` | blake_claim_blockhash, blake_claim_txid, secret_hash |
| `btc-refunded` | btc_refund_blockhash, btc_refund_txid, secret_hash |

Rules that are not visible in the table:

- Amounts are decimal strings, never floats, never finer than one base unit.
- `secret_hex` is forbidden on the wire. Alice's secret never travels; Bob learns it from the
  Bitcoin claim or from `revealed_secret_hex` in his own record.
- `swap_id` is twelve lowercase hex characters, and under protocol v2 it is also the listing's
  `d` tag and every message's `d` tag.
- `timeout_policy_version` must be `1.5`. That version is what carries the recovery budget: the
  BLAKE window is the Bitcoin window plus `bob_recovery_seconds`, and an offer whose windows
  do not preserve that budget is refused. A client that gets this arithmetic wrong is refused
  at the first message, which is the right place.
- The canonical JSON is compact, keys sorted, no HTML escaping. The event id is the hash of the
  event, so two clients that serialise the same object differently cannot produce the same
  event, and a relay would store two events for one fact.

## 3. Market messages

| type | version | fields besides `type` and `version` |
|---|---|---|
| `market-offer` | 2 | base, quote, direction, blake_amount, btc_sats, created_at, expires_at, published_at, nonce |
| `market-take` | 2 | offer_id, maker, base, quote, blake_amount, btc_sats, created_at, nonce, direction, taker, maker_role, taker_role |
| `market-match` | 2 | offer_id, take_id, swap_id, maker, maker_identity, identity, taker, base, quote, blake_amount, btc_sats, created_at, direction, maker_role, taker_role |
| `market-cancel` | 1 | offer_id, created_at |

Version 1 of the market messages exists and is still read: v1 had one direction (`side: sell`)
and no role fields. Version 2 made the direction explicit and derived the roles from it. A
client that only implements v2 will see v1 listings and refuse them as unsupported, which is
correct and loses only those listings.

The tags are part of the signature and are checked against the content: `d` is the deal id,
`direction` must match the message's direction, and the offer's `expiration` must be the content's `expires_at` plus the one-day grace (a reader
accepts anything in `[expires_at, expires_at + 86400]`). A reader that trusts the content and ignores the tag would let a relay rewrite
which side funds which chain.

## 4. The envelope

Under protocol v2 every message is an addressable event: kind 30340..30350, one kind per type,
`d` = the deal id, `expiration` = the unix second the message stops mattering. The kinds and
the expiry arithmetic are in `docs/PROTOCOL_V2.md`.

During the migration each message is also published as a kind-1 event with the pre-v2 topic
tag, and readers accept both shapes. A third client can implement either:

- Only v2, and it will interoperate with this build and not with a pre-v2 one.
- Only v1 (kind 1), and it will interoperate for as long as the twin is published.
- Both, which is what this build does and what a client should do while both are in the wild.

The twin is the compatibility mechanism, not a second protocol: same content bytes, different
envelope, and the addressable event wins when both are present.

## 5. What a second implementation already proves

`internal/rigsuites` runs this engine against the Python reference in both directions over a
shared spool and the local regtest rig: every message the Go side writes is parsed by the
Python engine and vice versa, and each side loads the records the other wrote. That is not a
claim that the prose is complete; it is evidence that two independent implementations agree on
the bytes, which is the only kind of evidence that matters here.

`pkg/wire` is a port of `swap_wire.py` with its strictness preserved deliberately, including
the refusal of duplicate JSON keys and of an integer that arrives as a float.

## 6. The gap, stated plainly

`docs/INTEROP_VECTORS.json` is that file. It holds one of every settlement and market message,
built from fixed keys, fixed times and a fixed secret hash, with the content and the event id
each side must produce. The ids are the test: a field name, a key order, an amount rendering or
a tag that only one implementation emits changes the id, and the comparison fails before any
money exists.

- `internal/vectors` builds the set; `go test ./internal/vectors/` fails when the committed file
  and the builders disagree, so drift is a red test rather than a surprise in the field.
- Regenerating it is `UPDATE_VECTORS=1 go test ./internal/vectors/`, and the diff is the review.
- Signatures are deliberately absent: a BIP-340 signature may use auxiliary randomness, so it
  is not a stable byte string. The event id is, and that is what a consumer compares.

What the vectors cover and what they do not: the settlement messages are direction-agnostic,
because a settlement `offer` names Alice's contract keys and never says which asset she gives,
so one set covers both trade directions. The market vectors are one direction
(`blake-for-btc`); the other direction is the same shapes with `direction` and the role fields
swapped, and a second listing would be four more vectors. That is the next addition, not a
correctness gap in what is there.

What a vector file cannot do is make the other client read it.

The other gap is the HTLC itself. Script templates are in `docs/PROTOCOL.md` and implemented in
`pkg/contract`, but there is no cross-implementation test of the script bytes: the Python
reference and this engine both fund against their own construction, and a divergence there
would only be visible when a counterparty refuses a funding announcement, or when a claim that
one side built cannot be spent by the other. A third client must be handed the script bytes for
a fixed set of parameters, and the same ids-as-test discipline applies.
