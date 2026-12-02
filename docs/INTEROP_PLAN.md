# What we take from Mostro and NIP-69, and what we refuse

The rule this document applies: one purpose, one encoding. Where a published standard already
owns a purpose we use it rather than inventing a second shape for the same thing. Where our
purpose is different, we keep a different kind and say in its first paragraph what it is not,
so nobody reaches for the nearest similar-looking standard and misuses it.

Mostro is the reference implementation of the closest neighbouring protocol: Lightning P2P fiat
escrow over Nostr. Its message and event conventions are worth mining. Its settlement model is
the one we built the opposite of, and taking its escrow would delete the only claim we can make
that it cannot.

## 1. Adopt: NIP-69's status vocabulary for the market lane

Today: an offer is kind 30340 with the terms in the content and no status field. A take is a
separate kind, a cancel is a separate kind, and a client works out what is live from what it has
seen rather than from a field.

NIP-69 puts the state of a listing in an `s` tag with five values: `pending`, `in-progress`,
`success`, `canceled`, `expired`. That is exactly the purpose our market lane has: an offer that
can be taken, an offer that a taker has started on, an offer that completed, one withdrawn, one
timed out.

Adopt those five strings, in an `s` tag, on the offer event. Do not reuse them for the swap's own
state: `BLAKE_FUNDED`, `BTC_CLAIMED` and the rest are facts about a deal, not about a listing,
and they stay in the content of the settlement kinds where they are.

The change: `marketflow.BuildOffer` writes `["s", "pending"]`; the accept path republishes the
offer with `s=in-progress`; completion writes `s=success`; cancel writes `s=canceled`; the expiry
sweep writes `s=expired`. The reader prefers the status tag over inferring from the presence of a
take event.

Test: a table test over the five transitions, and one that a swap state string in an `s` tag is
rejected by the market decoder.

## 2. Adopt: `published_at` beside `created_at`

An addressable event is republished on every state change, so `created_at` moves and the age of
the offer is lost. NIP-69 splits them: `published_at` is written once and survives updates.

The change: add `published_at` to the offer, keep it across every republish, and have the
market list sort and age by it, falling back to `created_at` when absent.

## 3. Adopt: `y` platform and `z` document tags

NIP-69 tags every event with `y` (platform) and `z` (document type). We have neither, so an
event of ours is identifiable only by its kind number, and a relay operator writing policy has to
name eleven kinds.

The change: every coordination event gets `["y", "blake-swap"]` and `["z", <type>]`, where
`<type>` is the message type we already have in the content (`offer`, `take`, `cancel`,
`settlement`, `blake-funded`, `btc-funded`, `btc-claimed`, `blake-claimed`, `btc-refunded`).
The relay policy can then be written per `y` instead of per kind, and a client that does not know
our kind table can still tell our events apart.

## 4. Adopt: two expiry tags with two meanings

NIP-69 carries both `expires_at` (the object stops being valid) and `expiration` (NIP-40: the
relay may forget the event). We have only `expiration`, which we set to the last moment the
message can matter, and that conflates the two.

The change: `expires_at` goes in the content of every offer and settlement offer, meaning "after
this, refuse to take it"; `expiration` stays the NIP-40 tag, set to `expires_at` plus a grace
window so a relay does not delete an event while a client is still acting on it.

Test: a relay-side test that an expired offer is rejected by the taker even while the event is
still on a relay, and a client-side test that the grace window is positive.

## 5. Adopt: a per-deal key with an identity proof inside the content

Today an offer and a take are signed by the vault's single Nostr identity. Every listing and
every take by the same person is therefore linkable on a public relay, and the relay can count a
participant's whole trade history without asking.

Mostro solved this already: index 0 of the derivation is the identity, index N is a per-trade key,
the trade key signs the event, and the identity key signs a domain-tagged proof that travels
inside the encrypted content. The relay sees only the trade key; the counterparty can verify the
identity if it needs to.

We take the shape and keep our own derivation. The change:

- Merchants derive offer keys at `m/44'/1237'/30340'/0/N`, where N is a monotonic counter stored
  beside the vault, and the market panel shows the identity, not the offer key.
- The offer and take events are signed by the offer key.
- The content gains an `identity` field: `{"pubkey": <identity hex>, "sig": <signature over
  "blake-swap-identity:<offer pubkey hex>:<content without the identity field>">}`. The proof is
  checked before any other field is trusted, and the binding to the offer pubkey stops a proof
  being grafted onto another event, the same construction Mostro uses for transport v2.
- The counterparty learns the identity only if the deal proceeds, which is the point: a take that
  is refused costs the taker nothing but leaves no link.

Test: an offer signed by an offer key with a valid proof is accepted; a proof signed for a
different offer key is refused; an offer with no proof is still accepted (identity is optional),
and the market list does not correlate two offers from one merchant.

## 6. Adopt: NIP-65 relay list for the market

We carry one relay in the head plan and the market panel. NIP-65 (kind 10002) is the standard way
to publish the relays a client reads, and Mostro uses it for its instances.

The change: publish a 10002 with the market relay when the market is configured, and read it when
the panel has no relay set. One event, no new kind, no new config format.

## 7. Adopt: a documented first-contact proof of work

Mostro's anti-spam for the anonymous lane is NIP-13 proof of work with a difficulty the instance
publishes, higher for a first contact than for a message in an open trade. Our relay rate limits,
which is a per-IP control that does not stop a distributed flood and does not cost the sender
anything.

The change: the relay policy and the app agree on a first-contact difficulty for kind 30341
(take) and 30340 (offer), published as a number in our docs and in the market panel so a client
can mine it before sending. Not a new event, not a new tag on the offer: `pow` is a relay policy
input, and the client's job is to read the number.

## 8. Do not adopt: kind 38383 for our offers

NIP-69 is a fiat order book: `f` is an ISO-4217 currency or a stablecoin code, `premium` is a
percentage off the market rate, `price`/`amt` are one asset against another's currency. A BLAKE
for BTC swap is a barter between two Bitcoin chains. Publishing it as 38383 would put an order in
other platforms' books that they cannot price, with a `f` value that is not a currency and a
`premium` that means nothing.

So the market keeps 30340, and takes the NIP-69 tag conventions above so that it is legible
without lying about what it is. If we ever add a BTC for fiat settlement leg, that leg is a
genuine 38383 and should be published as one, separately from the swap.

## 9. Do not adopt: hold invoices, escrow daemons, bonds, solvers

Mostro's sats sit in `mostrod`'s LND for the trade's duration. It cannot pay itself, but it
chooses whether the seller is refunded or the buyer is paid, and the only check on that choice is
a solver key the operator registered. That is a central point of failure with a dispute process
painted over it.

In our swap the claim and refund branches are script terms: Alice claims with the secret before
`btc_timeout`, Bob refunds after it, and the same on the other chain. There is no key that can
send the coins elsewhere, and no role whose absence stops a refund. Adding a hold invoice, a
bond, or a solver would add a second custodial object and an authority we cannot enforce, and it
would let a reader conclude the two protocols have the same trust model, which is the one thing
they do not share.

Concretely, we do not define a dispute kind (38386), an admin action set, a bond invoice, or a
`cant-do`-style solver vocabulary. The refusal text in our content is enough, and the timeout in
the terms is the whole dispute mechanism.

## 10. Do not adopt: an encrypted DM lane for coordination

Mostro's messages are private because a fiat trade's details are nobody's business, and it needs
a private lane to protect the fiat account, the counterparty's identity and the chat.

Our coordination is public by construction. The settlement offer, the accept, the funding
announcements and the claims are signed statements about on-chain facts, and the counterparty
verifies them against the chain, not against the messenger. A private lane would add an envelope,
a key rotation and a second transport without removing a single exposure, because the funding and
claim transactions name the scripts anyway.

If a text chat is ever added it uses NIP-17/NIP-59 unmodified. We do not invent a second private
message format.

## 11. Do not adopt: `rate`, `restore-session`, `trade_index` on the wire

Those exist in Mostro because the daemon is the only place the trade state lives: the client is
stateless and asks the node what it was doing. Our vault holds the state, the swap record and the
seed, so there is nothing to ask a stranger for and nobody to ask it of. Keep them out.

## Order of work

1. Tags first (items 2, 3, 4): they are additive, they break nothing, and every later item
   depends on `published_at` and `z` being there.
2. Status (item 1): one field, five values, plus the republish paths.
3. Relay list (item 6): independent, one event.
4. Per-deal keys with identity proof (item 5): the only change that touches signing, so it goes
   after the tag work is settled and it lands with the tests above.
5. First-contact PoW (item 7): last, because it needs the relay policy and the market panel to
   agree on a number, and a wrong number is a wall for every client.

## Definition of done

- Every coordination event carries `y`, `z`, `published_at`, `expires_at` and `expiration`, and
  the relay policy can be written per `y`.
- The market lane's state is readable from `s` alone, and no swap state string appears in it.
- Two offers by one merchant are not linkable from the relay's view.
- The docs say, in one sentence each, why 38383, hold invoices, bonds, solvers and the DM lane are
  not used here.
