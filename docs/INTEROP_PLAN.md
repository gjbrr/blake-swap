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

Built, with the writer half withdrawn. `market.Status` is the closed vocabulary, `marketflow.OfferState`
is an alias of it so there is one vocabulary rather than a mapping table, `BuildOffer` writes
`["s", "pending"]`, and the reader honours any valid `s` it finds: `DeriveState` returns the signed
status when one is present and derives the rest from evidence. A swap state in `s` is refused by the
decoder.

What is *not* built is the republishing of a listing to change its status. It was, and the e2e proved
why it cannot be: a listing is an addressable event, so a republish **replaces** it, and the take and
the match name the listing by event id. The run showed it exactly — the maker accepted a take, the
acceptance republished the listing as in-progress with a new id, the relay kept only the new event,
and the taker could no longer resolve the offer its match referenced, so the match was dropped and
the negotiation stalled. The relay behaved correctly; the writer was wrong.

The rule that replaces it: a listing is never replaced while it is part of a negotiation, so the
status it carries is the one it was published with, and the transitions are derived from the evidence
that already settles them — a match means in-progress, a cancellation means canceled, the deadline
means expired, and a settled deal is a fact about the swap, not about the advertisement. That is what
the market lane did before this item and what it still does; the difference is that the vocabulary is
now fixed, validated, read in preference to inference, and available to a maker that publishes a
listing which is already over (a settlement that outlived its advertisement).

The alternative, for a later change and not for this one: reference the listing by its slot (`d`,
which is already on every take and match) rather than by event id, and resolve "the offer" to the
newest event in that slot. That would let a status republish coexist with the negotiation records at
the cost of the exact-event binding. It is a protocol change with its own tests, not a patch.

Test: `TestASwapStateIsNotAListingState` is the refusal of a swap state in `s`;
`TestDeriveStatePrefersTheStatusTag` is the reader preferring a signed status over inference; and
`TestAnExpiredOfferIsRefusedWhileItIsStillOnTheRelay` covers the taker's side of item 4.

## 2. Adopt: `published_at` beside `created_at`

An addressable event is republished on every state change, so `created_at` moves and the age of
the offer is lost. NIP-69 splits them: `published_at` is written once and survives updates.

The change: add `published_at` to the offer, keep it across every republish, and have the
market list sort and age by it, falling back to `created_at` when absent.

Built: it is a content field beside `created_at`, written once by `BuildOffer` and carried by
a republish that rebuilds the listing with `PublishedAt` pinned (there is no republish command:
item 1 withdrew it); `market.Offer.Age()` is the accessor and the book sorts by it. The expiry invariant
moved with it: the deadline must be after the *first publication*, not after the event that carries
it, because the republish that reports an expiry is signed after the deadline on purpose.

## 3. Adopt: `y` platform and `z` document tags

NIP-69 tags every event with `y` (platform) and `z` (document type). We have neither, so an
event of ours is identifiable only by its kind number, and a relay operator writing policy has to
name eleven kinds.

The change: every coordination event gets `["y", "blake-swap"]` and `["z", <type>]`, where
`<type>` is the message type we already have in the content (`offer`, `take`, `cancel`,
`settlement`, `blake-funded`, `btc-funded`, `btc-claimed`, `blake-claimed`, `btc-refunded`).
The relay policy can then be written per `y` instead of per kind, and a client that does not know
our kind table can still tell our events apart.

Built: `<type>` is exactly the content's `type` value, not a second name for it: the market lane's
types are `market-offer`, `market-take`, `market-cancel` and `market-match`, and the settlement
lane's are `offer`, `accept`, `blake-funded`, `btc-funded`, `btc-claimed`, `blake-claimed` and
`btc-refunded`. A shorter alias would have been a mapping table, and a mapping table is a place for
two names to disagree. `event.CheckPlatform` refuses an event whose `y` or `z` disagrees with what
it claims to be, and tolerates absence so a message from before the tags existed still reads.

## 4. Adopt: two expiry tags with two meanings

NIP-69 carries both `expires_at` (the object stops being valid) and `expiration` (NIP-40: the
relay may forget the event). We have only `expiration`, which we set to the last moment the
message can matter, and that conflates the two.

The change: `expires_at` goes in the content of every offer and settlement offer, meaning "after
this, refuse to take it"; `expiration` stays the NIP-40 tag, set to `expires_at` plus a grace
window so a relay does not delete an event while a client is still acting on it.

Built, with one deviation. The market offer keeps `expires_at` in its content, and the NIP-40 tag is
now `event.ExpirationFor(expires_at)`: a day of grace, applied to every coordination and market event
this client publishes. `ParseOffer` accepts a tag between the deadline and that grace and refuses
anything outside it, in both directions, because a tag before the terms lets a relay delete a live
offer and a tag past the grace keeps a dead one.

The deviation: the settlement offer does **not** get a second `expires_at` field. Its validity end is
`created_at + blake_timeout_window_seconds`, already signed, already checked on receipt and already
used to derive a reply's expiry. A second field that must equal that formula is a second authority
over one instant, and because the wire schema has no optional fields, adding it would make every
existing producer unable to trade with this one for no new fact. The market offer is where an
independent expiry is needed, because a listing outlives the terms it describes.

Test: `TestAnExpiredOfferIsRefusedWhileItIsStillOnTheRelay` (the taker refuses an offer whose event
the relay still holds), `TestExpirationOutlivesTheTerms` (the grace is positive and exactly the
constant), and the forged-expiration case in `TestOfferCarriesAnExpirationTag` (both directions).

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

Built, with three changes that the paragraph above could not survive as written.

**The derivation is not a BIP32 path.** The identity is a bare 32-byte Nostr secret with no chain
code, so there is no BIP32 root and `m/44'/1237'/30340'/0/N` would be a name that derives nothing.
The listing key is `HMAC-SHA256(identity secret, "blake-swap-listing-key:" + deal id)`, taken as a
scalar. The *index* is the listing's own deal id rather than a counter: the id is already in the
signed event, so the maker re-derives the key at any time and there is no counter to lose, restore or
reset. `keys.ListingKey` is the only implementation, and `marketflow.SigningKey` wraps it in the shape
a publisher needs.

**The identity proof does not travel with the offer.** The offer's content is public: a proof inside it
is a pubkey on the relay, which is exactly the link the listing key exists to break. It would have
satisfied the letter of the item and defeated its purpose. Instead:

- the offer carries no identity at all, and `ParseOffer` refuses an offer whose content claims one, so
  a reader is never tempted to trust an unverified name;
- the maker finds its own listings by re-deriving the key (`ListedOffer.OwnedBy`), which answers "mine"
  from signed events with nothing published and nothing stored;
- the identity is revealed by the *match*: the match is signed by the listing key, carries
  `maker_identity`, and carries `{"pubkey", "sig"}` over
  `"blake-swap-identity:<match signer pubkey>:<match content without the proof>"`. `ParseMatch` checks
  the proof before reading any other field, refuses a proof bound to another signing key, and requires
  the proven identity to be addressed in the event's `p` tags so a client can find its own matches.

Takes keep the taker's identity signature: a take is the act of entering a trade, the maker binds the
swap to that identity, and a per-take key would have to be revealed one message later anyway.

The cancel is signed by the listing key, so a withdrawal is checkable against the listing's author
without revealing who that is.

Test: `TestTwoListingsByOneMerchantShareNoKey` (two offers, two keys, neither the identity),
`TestTheMerchantRecognisesItsOwnListings`, `TestTheMatchRevealsTheIdentity`,
`TestAProofForAnotherListingKeyIsRefused`, and `TestAnOfferClaimingAnIdentityIsRefused`.

## 6. Adopt: NIP-65 relay list for the market

We carry one relay in the head plan and the market panel. NIP-65 (kind 10002) is the standard way
to publish the relays a client reads, and Mostro uses it for its instances.

The change: publish a 10002 with the market relay when the market is configured, and read it when
the panel has no relay set. One event, no new kind, no new config format.

Built: `market.set-relays` publishes the list after storing it, and a market read with nothing
configured fetches this identity's published list from the default relay and stores it, because a
bootstrap has to look somewhere and the list it finds is this participant's own published preference.
A failure to publish is reported on the command's output rather than swallowed, and it does not undo
the local setting. `nostr.BuildRelayList`, `nostr.ParseRelayList` and `nostr.FetchRelayList` are tested
against a loopback relay, including an entry this client cannot dial (refused, not skipped).

## 7. Adopt: a documented first-contact proof of work

Mostro's anti-spam for the anonymous lane is NIP-13 proof of work with a difficulty the instance
publishes, higher for a first contact than for a message in an open trade. Our relay rate limits,
which is a per-IP control that does not stop a distributed flood and does not cost the sender
anything.

The change: the relay policy and the app agree on a first-contact difficulty for kind 30341
(take) and 30340 (offer), published as a number in our docs and in the market panel so a client
can mine it before sending. Not a new event, not a new tag on the offer: `pow` is a relay policy
input, and the client's job is to read the number.

**Status: the client half is built, and the relay does not enforce a difficulty.** The client
mines first contact to `FirstContactDifficulty` (see `docs/PROTOCOL_V2.md`), and orly's policy has
`min_pow` (leading zero bits on the event id) but the deployed policy leaves it unset, because the
relay cannot tell a first contact from a later message. An earlier version of this section said the
client half was missing; it was not, and a client built to that sentence would have mined nothing.
A relay that sets `min_pow` checks the claimed id before the signature step and refuses with a
`pow:` prefix that names both the event's
bits and the rule's. The policy document in the torly tree (`POLICY.md`) documents the field and the refusal. The binary is
deployed to both relays on the VPS (`torly` and `torly-swap`), with the policy unchanged, so nothing
asks for work yet.

The client half is built too. `event.Mine` varies a nonce tag until the event id has the target
number of leading zero bits, and it does not sign while it works: the id is the hash of the event
without the signature, so an attempt is one hash and the Schnorr signature is made once at the end.
`FirstContactDifficulty` is 12 bits in `marketflow`: 4096 hashes, tens of milliseconds on a host and
a fraction of a second in the browser worker. Offers, takes and republished listings all carry it,
because the relay's rule is on the kind and a status republish is still a 30340 event. The market
screen shows the number, since a client that mines work no relay asks for is wasting its own time.

The e2e relay policy now requires 12 bits on 30340 and 30341, so the browser flow is the enforcement
test: if the client stops mining, publishing fails at the first step rather than months later.

Deployed, in the order the rule requires:

1. the client that mines went to `/var/www/swaprelay` first (page, worker and index; the previous
   three files are in `/var/www/swaprelay.bak-20261202174559`);
2. it published through the live relay: an offer signed by a listing key whose id begins `0001`
   (fourteen bits of work) was `ACCEPTED`, and its cancellation was `ACCEPTED` after it;
3. then the live policy got its rules: `30340` and `30341` each now carry `"pow": 12`, `30342` and
   `30343` are their own rule without it, and the relay was restarted with the new policy after a
   throwaway instance had loaded it once on a spare port.

The enforcement is checked on the live relay, not only in the harness: an offer built with no work
was refused with `pow: this event has 1 bits of work, the policy asks for 12`. The relay's
per-connection rate limit stays as well: work raises the price of a flood without making a legitimate
client wait.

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

- Every coordination event carries `y`, `z` and `expiration`, every offer carries `published_at` and
  `expires_at`, and the relay policy can be written per `y`. Published-at is on offers only, and
  `expires_at` is on offers only: the settlement lane's expiry is derived from its own timeout window
  and a second field would be a second authority over the same instant (see item 4).
- The market lane's state is readable from `s` when the maker writes one, and otherwise from the
  evidence that settles it, and no swap state string appears in `s`.
- Two offers by one merchant are not linkable from the relay's view.
- The docs say, in one sentence each, why 38383, hold invoices, bonds, solvers and the DM lane are
  not used here.

## Status

| item | state |
| --- | --- |
| 1 status vocabulary | done for the vocabulary, the tag and the reader; the republish-to-change-status writer is withdrawn, see item 1 |
| 2 published_at | done |
| 3 y and z tags | done |
| 4 expiry tags and grace | done, with the settlement-offer deviation above |
| 5 per-listing key and identity proof | done, with the derivation and proof-placement changes above |
| 6 NIP-65 relay list | done |
| 7 first-contact proof of work | done and deployed: the client mines 12 bits into offers, takes and republishes; the live relay's policy requires it and refuses an unmined event with the bit counts named |
