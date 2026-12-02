package worker

import (
	"context"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gjbrr/blake-swap/pkg/amount"
	"github.com/gjbrr/blake-swap/pkg/event"
	"github.com/gjbrr/blake-swap/pkg/market"
	"github.com/gjbrr/blake-swap/pkg/marketflow"
	"github.com/gjbrr/blake-swap/pkg/marketops"
	"github.com/gjbrr/blake-swap/pkg/nostr"
	"github.com/gjbrr/blake-swap/pkg/proto"
	"github.com/gjbrr/blake-swap/pkg/swap"
	"github.com/gjbrr/blake-swap/pkg/view"
)

// SecretRelays is the vault value holding the market's relay list.
//
// Relays are not secret, but they live beside the identity because they are this
// participant's configuration: the browser client is the product, and where it reads the
// market from is a choice the person using it makes, not one the build makes for them.
const SecretRelays = "relays"

// DefaultRelays is the market's fallback when nothing is configured.
//
// One public relay is a weak default on purpose: it is enough to see a market, and a client
// that shipped a longer list would be quietly choosing a network for its user.
var DefaultRelays = []string{"wss://nos.lol"}

// marketDomain is the browser's market: reading it, and publishing into it.
//
// It is the same code the CLI's market commands run — the same builders, the same
// validators, the same evidence-based state derivation — with two differences that matter in
// a browser: the connection is a `platform.WebSocket` rather than a host socket, and the
// signing identity comes from the unlocked vault rather than from a key file.
type marketDomain struct {
	vault *vaultDomain
	// dialer is the platform seam. It is injectable so the whole domain can be tested
	// against a relay stub without a browser.
	dialer nostr.Dialer
	// engine builds the swap engine, which the accept path uses to create and publish the
	// swap a take or a match produces. It is a function rather than a field because the
	// engine is rebuilt per call from the vault, exactly as the engine domain does.
	engine func(ctx context.Context) (*swap.Engine, error)
	// now is the clock, for evidence-based expiry decisions.
	now func() time.Time
	// syncCatchUp advances the chains a swap's timeouts will be built from. It is nil on a
	// deployment that reads heights from a node, because a node is already at its tip.
	//
	// A swap's locktimes are absolute heights computed from this wallet's chain position,
	// and the counterparty nets them against its own height. A head that is one block
	// behind therefore offers a window that is already a block short, and the other side
	// refuses it with a safety failure: the plan has to be built from the tip.
	syncCatchUp func(context.Context)
}

// newMarketDomain builds the market domain over a vault and a dialer.
func newMarketDomain(vault *vaultDomain, dialer nostr.Dialer) *marketDomain {
	return &marketDomain{vault: vault, dialer: dialer, now: time.Now}
}

// clock is the domain's clock.
//
// It is a method rather than a field read because a domain built as a literal (a test, or a
// second wiring in the worker) has no clock, and a nil function called on a market read is a
// panic in the middle of a screen rather than a default.
func (d *marketDomain) clock() time.Time {
	if d.now == nil {
		return time.Now()
	}

	return d.now()
}

// withCatchUp returns the domain with the chain catch-up the accept path needs.
func (d *marketDomain) withCatchUp(sync func(context.Context)) *marketDomain {
	d.syncCatchUp = sync

	return d
}

// catchUp advances the chains before a swap is built from their heights.
func (d *marketDomain) catchUp(ctx context.Context) {
	if d.syncCatchUp != nil {
		d.syncCatchUp(ctx)
	}
}

// withEngine returns the domain with the engine builder the accept path needs.
func (d *marketDomain) withEngine(build func(context.Context) (*swap.Engine, error)) *marketDomain {
	d.engine = build

	return d
}

// Handle runs one market command.
func (d *marketDomain) Handle(ctx context.Context, request proto.Request) proto.Result {
	switch request.Command {
	case "market.relays":
		relays, err := d.relayList(ctx)

		if err != nil {
			return failed(request.Command, err)
		}

		text := "relays: " + strings.Join(relays, ", ")

		//
		// Nothing configured: the list this participant published is the list to use. The
		// read is bounded by the default relay because a bootstrap has to start somewhere.
		//
		if stored, err := d.vault.readSecret(ctx, SecretRelays); err == nil && stored == "" {
			if imported, err := d.importRelayList(ctx); err != nil {
				text += "\nrelay list: none published (" + err.Error() + ")"
			} else {
				relays = imported
				text = "relays: " + strings.Join(relays, ", ") + " (from the published relay list)"
			}
		}

		return withView(proto.Result{
			Command: request.Command,
			OK:      true,
			Text:    text,
		}, proto.MarketView{Relays: relays})

	case "market.set-relays":
		return d.setRelays(ctx, request)

	case "market.list":
		return d.list(ctx, request)

	case "market.publish":
		return d.publish(ctx, request)

	case "market.take":
		return d.take(ctx, request)

	case "market.takes":
		return d.takes(ctx, request)

	case "market.matches":
		return d.matches(ctx, request)

	case "market.accept-take":
		return d.acceptTake(ctx, request)

	case "market.accept-match":
		return d.acceptMatch(ctx, request)

	case "market.accept-reverse-match":
		return d.acceptReverseMatch(ctx, request)
	case "market.accept-reverse-offer":
		return d.acceptReverseOffer(ctx, request)

	case "market.ignore-match":
		return d.ignoreMatch(ctx, request)

	case "market.cancel":
		return d.cancel(ctx, request)
	}

	return proto.Result{
		Command: request.Command,
		Error:   "unsupported command: " + request.Command,
	}
}

// setRelays stores the participant's relay list.
func (d *marketDomain) setRelays(ctx context.Context, request proto.Request) proto.Result {
	relays := splitRelays(request.Args["relays"])

	if len(relays) == 0 {
		return proto.Result{Command: request.Command, Error: "at least one relay is required"}
	}

	for _, relay := range relays {
		if !strings.HasPrefix(relay, "ws://") && !strings.HasPrefix(relay, "wss://") {
			return proto.Result{
				Command: request.Command,
				Error:   "a relay must be a ws:// or wss:// URL: " + relay,
			}
		}
	}

	if err := d.vault.writeSecret(ctx, SecretRelays, strings.Join(relays, ",")); err != nil {
		return failed(request.Command, err)
	}

	//
	// The list is also published as a NIP-65 event, so the next client of this participant
	// finds the relays instead of being told them again. A relay refusing the publication
	// is reported rather than hidden, and it does not undo the local setting: the relays
	// this client uses are the ones the user just chose.
	//
	published := ""

	if built, err := d.publishRelayList(ctx, relays); err != nil {
		published = "\nrelay list: not published: " + err.Error()
	} else {
		published = "\nrelay list: published (event " + built.ID + ")"
	}

	return proto.Result{
		Command: request.Command,
		OK:      true,
		Text:    "relays set: " + strings.Join(relays, ", ") + published,
	}
}

// publishRelayList signs and publishes this participant's NIP-65 relay list.
func (d *marketDomain) publishRelayList(ctx context.Context, relays []string) (event.Event, error) {
	key, err := d.identity(ctx)

	if err != nil {
		return event.Event{}, err
	}

	built, err := nostr.BuildRelayList(key, relays, d.clock().Unix())

	if err != nil {
		return event.Event{}, err
	}

	client, err := d.client(ctx)

	if err != nil {
		return event.Event{}, err
	}

	// Published on its own: a relay list names no message type, so there is no pre-v2 twin
	// for it to have.
	if _, err := client.Publish(ctx, built); err != nil {
		return event.Event{}, err
	}

	if client.Cache != nil {
		_ = client.Cache.Put(ctx, built)
	}

	return built, nil
}

// importRelayList reads this participant's published relay list and stores it.
//
// It runs only when nothing is configured: the bootstrap needs somewhere to look, so it
// looks on the default relay, and a list found there is written to the vault because it is
// this participant's own published preference, not a stranger's suggestion. A configured
// list is never overwritten.
func (d *marketDomain) importRelayList(ctx context.Context) ([]string, error) {
	key, err := d.identity(ctx)

	if err != nil {
		return nil, err
	}

	client := &nostr.Client{
		Timeout: relayTimeout, DialTimeout: relayDialTimeout,
		Dialer: d.dialer, Relays: DefaultRelays, Cache: nostr.NewMemoryCache(),
		AuthKey: key,
	}

	relays, err := nostr.FetchRelayList(ctx, client, key.Public)

	if err != nil {
		return nil, err
	}

	if err := d.vault.writeSecret(ctx, SecretRelays, strings.Join(relays, ",")); err != nil {
		return nil, err
	}

	return relays, nil
}

// list reads the market and renders the offers that are open now.
func (d *marketDomain) list(ctx context.Context, request proto.Request) proto.Result {
	client, err := d.client(ctx)

	if err != nil {
		return failed(request.Command, err)
	}

	report, err := client.FetchReport(ctx, marketflow.MarketFilters(50)...)

	if err != nil {
		return failed(request.Command, err)
	}

	for _, seen := range report.Events {
		// Cache what verified: a relay's retention is not the protocol's history, and a
		// market read that forgets is a market read that invents cancellations.
		_ = client.Cache.Put(ctx, seen)
	}

	events := append([]event.Event{}, report.Events...)
	events = append(events, cachedEvents(ctx, client.Cache)...)

	entries, err := marketflow.Book(events, d.clock())

	if err != nil {
		return failed(request.Command, err)
	}

	read := "Nostr market read: " + strconv.Itoa(len(report.Events)) + " unique event(s) from " +
		strconv.Itoa(report.Answered) + "/" + strconv.Itoa(report.Relays) + " relay(s)"

	//
	// Two statuses have no moment of their own: a listing runs out when nothing happens,
	// and a deal finishes in a claim or a refund command somewhere else. Both are noticed
	// here, from what this client already holds, and the book is corrected in memory so the
	// screen shows the state this read just published.
	//
	if env, err := d.readEnv(ctx); err == nil {
		statuses, err := marketops.SweepListings(ctx, env, entries)

		if err != nil {
			read += "\nlisting status: " + err.Error()
		} else {
			moved := map[string]market.Status{}

			for _, status := range statuses {
				if status.Err == "" {
					moved[status.OfferID] = status.To
				}
			}

			for index := range entries {
				if next, ok := moved[entries[index].EventID()]; ok {
					entries[index].State = next
				}
			}

			if line := marketops.SweepSummary(statuses); line != "" {
				read += "\n" + line
			}
		}
	}

	open := marketflow.OpenOffers(entries)

	// The view says which offers are this participant's, which is what decides whether the
	// Market screen offers to take or to wait for a take.
	var identity *nostr.Key

	if key, err := d.identity(ctx); err == nil {
		identity = key
	}

	//
	// "Mine" is a question about the listing key, not about a stored list: each listing is
	// signed by a key derived from this identity and its deal id, so the answer is
	// recomputed from the book. Nothing has to remember which offers this client posted, and
	// nothing about the answer is visible to a relay.
	//
	var mine []marketflow.Entry

	for _, entry := range entries {
		if entry.Offer.OwnedBy(identity) {
			mine = append(mine, entry)
		}
	}

	//
	// The maker's screen has to show the takes on its own offers, and the book read above
	// cannot: a book is offers, cancellations and matches, and a take is none of those. The
	// take is also not in any market filter, because a take only means something relative
	// to the offer it names, so it is asked for by that offer's id.
	//
	// One round trip covers every open offer this participant made: the filter carries all
	// of their ids, and each take is then validated against the offer it claims.
	//
	takes, err := d.takesOn(ctx, client, mine)

	if err != nil {
		return failed(request.Command, err)
	}

	relays, _ := d.relayList(ctx)

	return withView(proto.Result{
		Command: request.Command,
		OK:      true,
		Text:    read + "\n" + renderBrowserMarket(open, d.clock().Unix()),
	}, view.Market(read, relays, open, mine, takes, nil, nil, identity,
		marketflow.FirstContactDifficulty))
}

// takesOn reads the valid takes of this participant's open offers.
//
// A take names its offer in an e tag, so one filter with every open offer id answers the
// whole screen. Everything the read returns is a candidate: TakesFor validates each one
// against the offer's terms, direction, roles and slot, and a take that fails any of those
// is not a take of that offer.
func (d *marketDomain) takesOn(
	ctx context.Context, client *nostr.Client, mine []marketflow.Entry,
) ([]marketflow.TakeEntry, error) {
	open := make([]marketflow.Entry, 0, len(mine))

	ids := make([]string, 0, len(mine))

	for _, entry := range mine {
		if !entry.Takeable() {
			continue
		}

		open = append(open, entry)
		ids = append(ids, entry.EventID())
	}

	if len(ids) == 0 {
		return nil, nil
	}

	report, err := client.FetchReport(ctx, nostr.Filter{
		Kinds: event.ReadingKinds(event.TypeMarketTake),
		ETags: ids,
		Limit: 200,
	})

	if err != nil {
		return nil, err
	}

	for _, seen := range report.Events {
		_ = client.Cache.Put(ctx, seen)
	}

	evidence := append([]event.Event{}, report.Events...)
	evidence = append(evidence, cachedEvents(ctx, client.Cache)...)

	var out []marketflow.TakeEntry

	now := d.clock()

	for index := range open {
		out = append(out, marketflow.TakesFor(&open[index].Offer, evidence, now)...)
	}

	return out, nil
}

// publish advertises one offer signed by this participant.
func (d *marketDomain) publish(ctx context.Context, request proto.Request) proto.Result {
	key, err := d.identity(ctx)

	if err != nil {
		return failed(request.Command, err)
	}

	blake, err := amount.ParseBlake(request.Args["blake"])

	if err != nil {
		return proto.Result{Command: request.Command, Error: "BLAKE amount: " + err.Error()}
	}

	// The market's sats argument is a whole number of satoshis, exactly as the CLI's
	// --sats is. Parsing it as a coin value would multiply it by a hundred million and
	// advertise a trade nobody asked for.
	sats, err := strconv.ParseInt(strings.TrimSpace(request.Args["sats"]), 10, 64)

	if err != nil || sats <= 0 {
		return proto.Result{
			Command: request.Command,
			Error:   "BTC amount: must be a positive whole number of satoshis",
		}
	}

	minutes := int64(60)

	if raw := strings.TrimSpace(request.Args["minutes"]); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)

		if err != nil || parsed <= 0 {
			return proto.Result{Command: request.Command, Error: "offer lifetime must be positive"}
		}

		minutes = parsed
	}

	direction := market.BlakeForBTC

	if raw := strings.TrimSpace(request.Args["direction"]); raw != "" {
		parsed, err := market.ParseDirection(raw)

		if err != nil {
			return proto.Result{Command: request.Command, Error: err.Error()}
		}

		direction = parsed
	}

	built, offer, err := marketflow.BuildOffer(key, marketflow.BuildOfferOptions{
		BlakeAmount: blake,
		BTCSats:     sats,
		Minutes:     minutes,
		Direction:   direction,
		CreatedAt:   d.clock().Unix(),
		PowBits:     marketflow.FirstContactDifficulty,
	})

	if err != nil {
		return failed(request.Command, err)
	}

	client, err := d.client(ctx)

	if err != nil {
		return failed(request.Command, err)
	}

	dealID, _ := built.TagValue("d")

	signing, err := marketflow.SigningKey(key, dealID)

	if err != nil {
		return failed(request.Command, err)
	}

	if _, err := client.PublishPair(ctx, built, signing); err != nil {
		return failed(request.Command, err)
	}

	action := view.Action(request.Command, "", "publish-market-offer")
	action.Message = built.ID
	action.Sender = key.Public
	action.Details = []proto.ActionFact{
		{Label: "direction", Value: string(offer.Direction)},
		{Label: "BLAKE", Value: offer.BlakeAmount.Format()},
		{Label: "BTC sats", Value: strconv.FormatInt(offer.BTCSats, 10)},
		{Label: "expires", Value: strconv.FormatInt(offer.ExpiresAt, 10)},
		{Label: "deal id", Value: dealID},
	}

	// The text is the CLI's shape, which the terminal and the worker's own tests read; the
	// view is what the page renders.
	return withView(proto.Result{
		Command: request.Command,
		OK:      true,
		Text: "MARKET OFFER PUBLISHED\noffer id: " + built.ID +
			"\ndeal id:  " + dealID +
			"\nmaker:    " + key.Public +
			"\ndirection: " + string(offer.Direction),
	}, action)
}

// take publishes this participant's take of one open offer.
func (d *marketDomain) take(ctx context.Context, request proto.Request) proto.Result {
	key, err := d.identity(ctx)

	if err != nil {
		return failed(request.Command, err)
	}

	offerID := strings.ToLower(strings.TrimSpace(request.Args["offer_id"]))

	if len(offerID) != 64 {
		return proto.Result{
			Command: request.Command,
			Error:   "offer_id must be the full 64-character Nostr event ID",
		}
	}

	client, err := d.client(ctx)

	if err != nil {
		return failed(request.Command, err)
	}

	report, err := client.FetchReport(ctx, marketflow.MarketFilters(50)...)

	if err != nil {
		return failed(request.Command, err)
	}

	events := append([]event.Event{}, report.Events...)
	events = append(events, cachedEvents(ctx, client.Cache)...)

	entries, err := marketflow.Book(events, d.clock())

	if err != nil {
		return failed(request.Command, err)
	}

	var selected *marketflow.Entry

	for index := range entries {
		if entries[index].EventID() == offerID {
			selected = &entries[index]

			break
		}
	}

	if selected == nil || !selected.Takeable() {
		return proto.Result{
			Command: request.Command,
			Error:   "Offer is not currently open. It may be expired, cancelled, invalid, or unavailable from this relay.",
		}
	}

	built, _, err := marketflow.BuildTake(key, marketflow.BuildTakeOptions{
		Offer: selected.Offer, CreatedAt: d.clock().Unix(),
		PowBits: marketflow.FirstContactDifficulty,
	})

	if err != nil {
		return failed(request.Command, err)
	}

	if _, err := client.PublishPair(ctx, built, key); err != nil {
		return failed(request.Command, err)
	}

	action := view.Action(request.Command, "", "take-market-offer")
	action.Message = built.ID
	action.Sender = key.Public
	action.Details = []proto.ActionFact{
		{Label: "offer id", Value: offerID},
	}

	return withView(proto.Result{
		Command: request.Command,
		OK:      true,
		Text: "MARKET OFFER TAKEN\noffer id: " + offerID +
			"\ntake id:  " + built.ID +
			"\ntaker:    " + key.Public,
	}, action)
}

// client builds a relay client from the configured relays.
func (d *marketDomain) client(ctx context.Context) (*nostr.Client, error) {
	relays, err := d.relayList(ctx)

	if err != nil {
		return nil, err
	}

	client := &nostr.Client{
		Timeout: relayTimeout, DialTimeout: relayDialTimeout,
		Dialer: d.dialer,
		Relays: relays,
		Cache:  nostr.NewMemoryCache(),
	}

	//
	// The publishing identity answers a NIP-42 challenge. A relay that requires
	// authentication refuses the event rather than the message, and an operator
	// reading "AUTH REQUIRED" about a message the policy allows has been told the
	// wrong thing.
	//
	if key, err := d.identity(ctx); err == nil {
		client.AuthKey = key
	}

	return client, nil
}

// relayList is the configured relay list, or the default.
func (d *marketDomain) relayList(ctx context.Context) ([]string, error) {
	return readRelayList(ctx, d.vault)
}

// readRelayList is the relay list every domain that talks to relays uses.
//
// The market and the settlement transport share it on purpose: a participant who
// configured where they read the market has configured where they coordinate, and two
// lists would be two answers to the same question.
func readRelayList(ctx context.Context, vault *vaultDomain) ([]string, error) {
	stored, err := vault.readSecret(ctx, SecretRelays)

	if err != nil {
		return nil, err
	}

	relays := splitRelays(stored)

	if len(relays) == 0 {
		return DefaultRelays, nil
	}

	return relays, nil
}

// identity is this participant's signing key, from the unlocked vault.
func (d *marketDomain) identity(ctx context.Context) (*nostr.Key, error) {
	secret, err := d.vault.readSecret(ctx, SecretIdentity)

	if err != nil {
		return nil, err
	}

	if secret == "" {
		return nil, errMissingIdentity
	}

	return nostr.NewKey(secret)
}

// errMissingIdentity is what a publish without a vault identity reports.
var errMissingIdentity = fmt.Errorf("set an identity before publishing to the market")

// splitRelays parses a comma or space separated relay list.
func splitRelays(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\n' || r == '\t'
	})

	relays := make([]string, 0, len(fields))

	for _, field := range fields {
		trimmed := strings.TrimSpace(field)

		if trimmed != "" {
			relays = append(relays, trimmed)
		}
	}

	return relays
}

// cachedEvents reads every cached event, which is the same merge the CLI does.
func cachedEvents(ctx context.Context, cache nostr.Cache) []event.Event {
	ids, err := cache.IDs(ctx)

	if err != nil {
		return nil
	}

	events := make([]event.Event, 0, len(ids))

	for _, id := range ids {
		stored, ok, err := cache.Get(ctx, id)

		if err != nil || !ok {
			continue
		}

		events = append(events, stored)
	}

	return events
}

// renderBrowserMarket is the market view, in the CLI's shape.
//
// The browser is not a different market: the same columns and the same wording mean an
// operator who has used one client can read the other.
func renderBrowserMarket(offers []marketflow.Entry, now int64) string {
	if len(offers) == 0 {
		return "\nNo valid open offers found.\n"
	}

	sorted := append([]marketflow.Entry{}, offers...)

	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Offer.CreatedAt != sorted[j].Offer.CreatedAt {
			return sorted[i].Offer.CreatedAt > sorted[j].Offer.CreatedAt
		}

		return sorted[i].EventID() > sorted[j].EventID()
	})

	var out strings.Builder

	out.WriteString("\nAVAILABLE BLAKE/BTC OFFERS\n")
	out.WriteString("==========================\n\n")

	for _, entry := range sorted {
		out.WriteString(entry.EventID()[:12] + "  " + entry.Offer.Maker[:12] + "  " +
			entry.Offer.BlakeAmount.Format() + " BLAKE  " +
			strconv.FormatInt(entry.Offer.BTCSats, 10) + " sats\n")
	}

	out.WriteString("\n" + strconv.Itoa(len(sorted)) + " open offer(s)\n")

	return out.String()
}

// ------------------------------------------------------------------ accept path ---

// vaultFiles keeps the market's durable records in the vault.
//
// The selection records and match bindings are the receipts a negotiation rests on, so they
// live where every other durable fact lives: sealed, in the one store the client has. The
// names are the same ones the CLI uses, so an operator who moves between the two front ends
// is looking at the same documents.
type vaultFiles struct{ vault *vaultDomain }

// Read implements marketops.Files.
func (f vaultFiles) Read(ctx context.Context, name string) ([]byte, error) {
	value, err := f.vault.readSecret(ctx, marketFilePrefix+name)

	if err != nil {
		return nil, err
	}

	if value == "" {
		return nil, fs.ErrNotExist
	}

	return []byte(value), nil
}

// Write implements marketops.Files.
func (f vaultFiles) Write(ctx context.Context, name string, data []byte) error {
	return f.vault.writeSecret(ctx, marketFilePrefix+name, string(data))
}

// Names implements marketops.TombstoneStore.
//
// The tombstones are sealed like every other market document, so the enumeration is over the
// vault's own secret names rather than over a filesystem the browser does not have.
func (f vaultFiles) Names(ctx context.Context, directory string) ([]string, error) {
	names, err := f.vault.store.SecretNames(ctx)

	if err != nil {
		return nil, err
	}

	prefix := marketFilePrefix + directory + "/"

	var found []string

	for _, name := range names {
		if !strings.HasPrefix(name, prefix) {
			continue
		}

		found = append(found, directory+"/"+strings.TrimPrefix(name, prefix))
	}

	sort.Strings(found)

	return found, nil
}

// Remove implements marketops.TombstoneStore.
func (f vaultFiles) Remove(ctx context.Context, name string) error {
	return f.vault.store.DeleteSecret(ctx, marketFilePrefix+name)
}

// marketFilePrefix keeps the market's documents in their own corner of the vault.
const marketFilePrefix = "market/"

// engineFor builds the engine the accept path needs.
func (d *marketDomain) engineFor(ctx context.Context) (*swap.Engine, error) {
	if d.engine == nil {
		return nil, fmt.Errorf("this worker's market domain has no engine")
	}

	return d.engine(ctx)
}

// readEnv builds the environment a market read needs: the relays, the identity and the
// durable documents, without a swap engine.
func (d *marketDomain) readEnv(ctx context.Context) (*marketops.Env, error) {
	key, err := d.identity(ctx)

	if err != nil {
		return nil, err
	}

	client, err := d.client(ctx)

	if err != nil {
		return nil, err
	}

	return &marketops.Env{
		Client:   client,
		Identity: key,
		Records:  d.vault.store,
		Files:    vaultFiles{vault: d.vault},
		Random:   randomReader{},
		Now:      d.now,
	}, nil
}

// acceptEnv builds the environment the market operations run in.
func (d *marketDomain) acceptEnv(ctx context.Context) (*marketops.Env, *swap.Engine, error) {
	key, err := d.identity(ctx)

	if err != nil {
		return nil, nil, err
	}

	engine, err := d.engineFor(ctx)

	if err != nil {
		return nil, nil, err
	}

	client, err := d.client(ctx)

	if err != nil {
		return nil, nil, err
	}

	return &marketops.Env{
		Client:   client,
		Identity: key,
		Records:  d.vault.store,
		Files:    vaultFiles{vault: d.vault},
		Engine:   engine,
		Random:   randomReader{},
		Now:      d.now,
	}, engine, nil
}

// takes lists the valid takes on one of this participant's offers.
func (d *marketDomain) takes(ctx context.Context, request proto.Request) proto.Result {
	offerID := strings.ToLower(strings.TrimSpace(request.Args["offer_id"]))

	if len(offerID) != 64 {
		return proto.Result{
			Command: request.Command,
			Error:   "offer_id must be the full 64-character Nostr event ID",
		}
	}

	env, _, err := d.acceptEnv(ctx)

	if err != nil {
		return failed(request.Command, err)
	}

	set, err := marketops.ReadTakeSet(ctx, env, offerID, 200, nil, false, false)

	if err != nil {
		return failed(request.Command, err)
	}

	read := "Nostr take read: " + strconv.Itoa(set.Candidates) + " unique event(s) from " +
		strconv.Itoa(set.Answered) + "/" + strconv.Itoa(set.Relays) + " relay(s)"

	var lines []string

	for _, take := range set.Takes {
		lines = append(lines, take.EventID+"\t"+take.Taker+"\t"+
			take.Take.BlakeAmount.Format()+" BLAKE\t"+
			strconv.FormatInt(take.Take.BTCSats, 10)+" sats")
	}

	text := read

	if len(lines) == 0 {
		text += "\nNo valid takes."
	} else {
		text += "\n" + strings.Join(lines, "\n")
	}

	market := view.Market(read, nil, nil, nil, set.Takes, nil, nil, env.Identity, 0)

	return withView(proto.Result{Command: request.Command, OK: true, Text: text}, market)
}

// matches lists the verified matches that name this participant.
func (d *marketDomain) matches(ctx context.Context, request proto.Request) proto.Result {
	env, err := d.readEnv(ctx)

	if err != nil {
		return failed(request.Command, err)
	}

	// The wider read, not the CLI's taker inbox: in the reverse direction the maker has to
	// see the match it published in order to import the taker's offer against it.
	found, err := marketops.MatchesNaming(ctx, env, 200)

	if err != nil {
		return failed(request.Command, err)
	}

	// A tombstone is this machine's opinion, not a fact about the evidence, so it filters the
	// listing and nothing else. Losing it would make an ignored match resurface on the next
	// refresh, which is the one thing "ignore" promises not to do.
	ignored, err := marketops.IgnoredMatchIDs(ctx, env, 0)

	if err != nil {
		return failed(request.Command, err)
	}

	kept := make([]marketflow.MatchEntry, 0, len(found))

	for _, match := range found {
		if ignored[match.Event.ID] {
			continue
		}

		kept = append(kept, match)
	}

	found = kept

	var lines []string

	for _, match := range found {
		lines = append(lines, match.Match.EventID+"\tswap "+match.Match.SwapID)
	}

	text := strconv.Itoa(len(found)) + " match(es)"

	if len(lines) > 0 {
		text += "\n" + strings.Join(lines, "\n")
	}

	market := view.Market("", nil, nil, nil, nil, found, nil, env.Identity, 0)

	// A match is not the same fact on both sides, and the page must not have to infer it
	// from a record: the taker imports a swap, while the reverse maker imports the taker's
	// protocol offer and only then has a swap at all.
	for index := range market.Matches {
		item := &market.Matches[index]

		record, err := env.Records.Load(ctx, item.SwapID)

		if err != nil {
			item.AwaitsOffer = item.Reverse && item.Mine

			continue
		}

		item.Imported = true
		item.AwaitsOffer = item.Reverse && item.Mine &&
			(record.NostrBobPub == nil || record.BlakeBobPub == nil || record.BTCBobPub == nil)
	}

	return withView(proto.Result{Command: request.Command, OK: true, Text: text}, market)
}

// acceptTake turns a signed take into a swap, as the offer's maker.
func (d *marketDomain) acceptTake(ctx context.Context, request proto.Request) proto.Result {
	// The swap this creates has absolute timeouts built from the chain heights, so the
	// chains are brought to their tips first: a plan built from a stale tip is a plan the
	// counterparty refuses.
	d.catchUp(ctx)

	takeID := strings.ToLower(strings.TrimSpace(request.Args["take_id"]))

	if len(takeID) != 64 {
		return proto.Result{
			Command: request.Command,
			Error:   "take_id must be the full 64-character Nostr event ID",
		}
	}

	env, _, err := d.acceptEnv(ctx)

	if err != nil {
		return failed(request.Command, err)
	}

	acceptance, err := marketops.AcceptTake(ctx, env, takeID, nil, marketops.TakeHooks{})

	if err != nil {
		return failed(request.Command, err)
	}

	// The reserved id is reported as a fact, not as a selected swap: there is no record
	// behind it yet, and a page that opened it would be opening nothing. In the reverse
	// direction the taker creates the record from the match.
	swapID := acceptance.SwapID

	if acceptance.Reverse {
		swapID = ""
	}

	action := view.Action(request.Command, swapID, "accept-market-take")
	action.Message = acceptance.MatchID
	action.Details = []proto.ActionFact{
		{Label: "direction", Value: string(acceptance.Direction)},
		{Label: "maker is protocol", Value: acceptance.MakerRole},
		{Label: "taker is protocol", Value: acceptance.TakerRole},
		{Label: "offer id", Value: acceptance.OfferID},
		{Label: "take id", Value: acceptance.TakeID},
		{Label: "match id", Value: acceptance.MatchID},
		{Label: "BLAKE", Value: acceptance.Blake.Format()},
		{Label: "BTC sats", Value: strconv.FormatInt(acceptance.BTCSats, 10)},
	}

	if acceptance.Reverse {
		// Not a swap yet: the id is reserved and the other side creates the record. Saying
		// so is the difference between "you have a swap" and "you have a negotiation".
		action.Details = append(action.Details,
			proto.ActionFact{
				Label: "swap id",
				Value: acceptance.SwapID + " (reserved; the record is created by the taker)",
			},
			proto.ActionFact{
				Label: "secret",
				Value: "not created: the maker of a btc-for-blake offer never chooses the hashlock",
			},
		)
	}

	if acceptance.Repeated {
		action.Details = append(action.Details, proto.ActionFact{
			Label: "note", Value: "this take had already been accepted; the existing swap was reused",
		})
	}

	text := "accepted take " + acceptance.TakeID + " as swap " + acceptance.SwapID +
		" (match " + acceptance.MatchID + ")"

	if acceptance.Reverse {
		text = "accepted reverse take " + acceptance.TakeID + "; reserved swap " +
			acceptance.SwapID + " and published match " + acceptance.MatchID
	}

	return withView(proto.Result{Command: request.Command, OK: true, Text: text}, action)
}

// acceptMatch imports the swap a market match binds, as the taker.
func (d *marketDomain) acceptMatch(ctx context.Context, request proto.Request) proto.Result {
	// The swap this creates has absolute timeouts built from the chain heights, so the
	// chains are brought to their tips first: a plan built from a stale tip is a plan the
	// counterparty refuses.
	d.catchUp(ctx)

	matchID := strings.ToLower(strings.TrimSpace(request.Args["match_id"]))

	if len(matchID) != 64 {
		return proto.Result{
			Command: request.Command,
			Error:   "match_id must be the full 64-character Nostr event ID",
		}
	}

	env, _, err := d.acceptEnv(ctx)

	if err != nil {
		return failed(request.Command, err)
	}

	imported, err := marketops.AcceptMatch(ctx, env, matchID, nil, marketops.MatchHooks{})

	if err != nil {
		return failed(request.Command, err)
	}

	action := view.Action(request.Command, imported.SwapID, "accept-market-match")
	action.Message = imported.TakeID
	action.Details = []proto.ActionFact{
		{Label: "match id", Value: imported.MatchID},
		{Label: "offer id", Value: imported.OfferID},
		{Label: "take id", Value: imported.TakeID},
		{Label: "maker", Value: imported.Maker},
		{Label: "BLAKE", Value: imported.Blake.Format()},
		{Label: "BTC sats", Value: strconv.FormatInt(imported.BTCSats, 10)},
	}

	if imported.Repeated {
		action.Details = append(action.Details, proto.ActionFact{
			Label: "note", Value: "this match had already been imported; the existing swap was reused",
		})
	}

	return withView(proto.Result{
		Command: request.Command,
		OK:      true,
		Text:    "imported match " + imported.MatchID + " as swap " + imported.SwapID,
	}, action)
}

// acceptReverseMatch imports a btc-for-blake match as its taker.
//
// In this direction the maker is protocol Bob and the taker is protocol Alice, so this is
// where the taker creates the secret against deadlines it derived itself — which is why it
// is a separate command rather than a flag on the forward one.
func (d *marketDomain) acceptReverseMatch(ctx context.Context, request proto.Request) proto.Result {
	// The swap this creates has absolute timeouts built from the chain heights, so the
	// chains are brought to their tips first: a plan built from a stale tip is a plan the
	// counterparty refuses.
	d.catchUp(ctx)

	matchID := strings.ToLower(strings.TrimSpace(request.Args["match_id"]))

	if len(matchID) != 64 {
		return proto.Result{
			Command: request.Command,
			Error:   "match_id must be the full 64-character Nostr event ID",
		}
	}

	env, _, err := d.acceptEnv(ctx)

	if err != nil {
		return failed(request.Command, err)
	}

	imported, err := marketops.ImportReverseMatch(ctx, env, matchID, nil, marketops.MatchHooks{})

	if err != nil {
		return failed(request.Command, err)
	}

	action := view.Action(request.Command, imported.SwapID, "accept-reverse-market-match")
	action.Message = imported.MatchID
	action.Details = []proto.ActionFact{
		{Label: "match id", Value: imported.MatchID},
		{Label: "maker", Value: imported.Maker},
		{Label: "taker", Value: imported.Taker},
		{Label: "BLAKE", Value: imported.Blake.Format()},
		{Label: "BTC sats", Value: strconv.FormatInt(imported.BTCSats, 10)},
		{Label: "direction", Value: "btc-for-blake"},
	}

	if imported.Repeated {
		action.Details = append(action.Details, proto.ActionFact{
			Label: "note", Value: "this match had already been imported; the existing swap was reused",
		})
	}

	return withView(proto.Result{
		Command: request.Command,
		OK:      true,
		Text:    "imported reverse match " + imported.MatchID + " as swap " + imported.SwapID,
	}, action)
}

// acceptReverseOffer imports the taker's protocol offer, as the reverse maker.
//
// This is the reverse direction's second step. The maker published the match and reserved the
// swap id; what is missing is the taker's signed offer, which is what he needs before he can
// fund. The state machine is shared with the CLI, including the crash window where his keys
// are durable and his accept message never left.
func (d *marketDomain) acceptReverseOffer(ctx context.Context, request proto.Request) proto.Result {
	// The swap this creates has absolute timeouts built from the chain heights, so the
	// chains are brought to their tips first: a plan built from a stale tip is a plan the
	// counterparty refuses.
	d.catchUp(ctx)

	matchID := strings.ToLower(strings.TrimSpace(request.Args["match_id"]))

	if len(matchID) != 64 {
		return proto.Result{
			Command: request.Command,
			Error:   "match_id must be the full 64-character Nostr event ID",
		}
	}

	env, _, err := d.acceptEnv(ctx)

	if err != nil {
		return failed(request.Command, err)
	}

	imported, err := marketops.AcceptReverseOffer(ctx, env, matchID, nil, marketops.MatchHooks{})

	if err != nil {
		return failed(request.Command, err)
	}

	action := view.Action(request.Command, imported.SwapID, "accept-reverse-swap-offer")
	action.Message = imported.MatchID
	action.Details = []proto.ActionFact{
		{Label: "match id", Value: imported.MatchID},
		{Label: "swap id", Value: imported.SwapID},
		{Label: "direction", Value: string(imported.Direction)},
		{Label: "maker is protocol", Value: "bob"},
		{Label: "taker is protocol", Value: "alice"},
		{Label: "Alice Nostr", Value: imported.Alice},
		{Label: "Bob Nostr", Value: imported.Bob},
		{Label: "BLAKE", Value: imported.Blake.Format()},
		{Label: "BTC sats", Value: strconv.FormatInt(imported.BTCSats, 10)},
	}

	switch {
	case imported.Recovered:
		action.Details = append(action.Details, proto.ActionFact{
			Label: "note",
			Value: "the handshake was recovered with the settlement keys already on disk; " +
				"the accept message has now been sent",
		})
	case imported.Repeated:
		action.Details = append(action.Details, proto.ActionFact{
			Label: "note",
			Value: "this offer had already been imported; the existing swap was reused",
		})
	default:
		if imported.Location != "" {
			action.Details = append(action.Details, proto.ActionFact{
				Label: "accept message", Value: imported.Location,
			})
		}
	}

	text := "imported reverse offer for match " + imported.MatchID + " as swap " + imported.SwapID

	return withView(proto.Result{Command: request.Command, OK: true, Text: text}, action)
}

// ignoreMatch tombstones one valid match locally.
//
// The tombstone is local and durable: nothing is published, no record is created and no funds
// move. The browser has no process environment to read a lifetime from, so its tombstones last
// until they are removed — the TTL the CLI can configure has no browser equivalent to configure
// it from, and inventing one would be a policy nobody chose.
func (d *marketDomain) ignoreMatch(ctx context.Context, request proto.Request) proto.Result {
	matchID := strings.ToLower(strings.TrimSpace(request.Args["match_id"]))

	if matchID == "" {
		return proto.Result{Command: request.Command, Error: "match_id is required"}
	}

	env, err := d.readEnv(ctx)

	if err != nil {
		return failed(request.Command, err)
	}

	ignored, err := marketops.IgnoreMatch(ctx, env, matchID, 0)

	if ambiguous, ok := marketops.IsAmbiguous(err); ok {
		return proto.Result{
			Command: request.Command,
			Error:   ambiguous.Error() + ": " + strings.Join(matchIDs(ambiguous.Candidates), ", "),
		}
	}

	if err != nil {
		return failed(request.Command, err)
	}

	action := view.Action(request.Command, "", "ignore-market-match")
	action.Message = ignored.MatchID
	action.Details = []proto.ActionFact{
		{Label: "match id", Value: ignored.MatchID},
		{Label: "swap id", Value: ignored.SwapID},
		{Label: "where", Value: "local tombstone, sealed in the vault"},
	}

	if ignored.AlreadyIgnored {
		action.Details = append(action.Details, proto.ActionFact{
			Label: "note", Value: "this match was already ignored; nothing changed",
		})
	}

	text := "ignored match " + ignored.MatchID

	if ignored.AlreadyIgnored {
		text = "match " + ignored.MatchID + " was already ignored"
	}

	return withView(proto.Result{Command: request.Command, OK: true, Text: text}, action)
}

// matchIDs lists the candidates of an ambiguous match prefix.
func matchIDs(candidates []marketflow.MatchEntry) []string {
	ids := make([]string, 0, len(candidates))

	for _, entry := range candidates {
		ids = append(ids, entry.Event.ID)
	}

	return ids
}

// cancel publishes this participant's cancellation of an offer they made.
func (d *marketDomain) cancel(ctx context.Context, request proto.Request) proto.Result {
	offerID := strings.ToLower(strings.TrimSpace(request.Args["offer_id"]))

	if len(offerID) != 64 {
		return proto.Result{
			Command: request.Command,
			Error:   "offer_id must be the full 64-character Nostr event ID",
		}
	}

	key, err := d.identity(ctx)

	if err != nil {
		return failed(request.Command, err)
	}

	client, err := d.client(ctx)

	if err != nil {
		return failed(request.Command, err)
	}

	env := &marketops.Env{Client: client, Identity: key, Now: d.now}

	offer, err := marketops.FetchEvent(ctx, env, offerID)

	if err != nil {
		return failed(request.Command, err)
	}

	listed, err := marketflow.ParseOffer(*offer, d.clock())

	if err != nil {
		return failed(request.Command, err)
	}

	//
	// Ownership is a question about the listing key, not about the event author: an offer is
	// signed by a key derived for it, and only the identity that derived it can cancel.
	//
	if !listed.OwnedBy(key) {
		return proto.Result{
			Command: request.Command,
			Error:   "SECURITY FAILURE: current Nostr identity is not the maker of this offer",
		}
	}

	built, _, err := marketflow.BuildCancel(key, marketflow.BuildCancelOptions{
		OfferID:   offerID,
		DealID:    listed.DealID,
		ExpiresAt: listed.ExpiresAt,
	})

	if err != nil {
		return failed(request.Command, err)
	}

	signing, err := marketflow.SigningKey(key, listed.DealID)

	if err != nil {
		return failed(request.Command, err)
	}

	report, err := client.PublishPair(ctx, built, signing)

	if err != nil {
		return failed(request.Command, err)
	}

	//
	// The listing itself is republished as canceled. The cancellation event says what
	// happened, and the status says it in the one place a client prefers: a reader that
	// has the republished listing needs no second event to know the offer is gone.
	//
	statusLine := ""

	if status, accepted, err := marketops.PublishListingStatus(
		ctx, env, *listed, market.StatusCanceled,
	); err != nil {
		statusLine = "\nlisting status: not republished: " + err.Error()
	} else {
		statusLine = "\nlisting status: canceled (" + status.ID + ", " +
			strconv.Itoa(accepted) + " relay(s))"
	}

	action := view.Action(request.Command, "", "cancel-market-offer")
	action.Message = built.ID
	action.Sender = key.Public
	action.Details = []proto.ActionFact{
		{Label: "offer id", Value: offerID},
		{Label: "relays accepted", Value: strconv.Itoa(report.Accepted) + "/" + strconv.Itoa(len(report.Relays))},
	}

	return withView(proto.Result{
		Command: request.Command,
		OK:      true,
		Text:    "cancelled offer " + offerID + " (event " + built.ID + ")" + statusLine,
	}, action)
}
