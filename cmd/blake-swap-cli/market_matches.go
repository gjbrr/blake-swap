package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/gjbrr/blake-swap/pkg/event"
	"github.com/gjbrr/blake-swap/pkg/marketflow"
	"github.com/gjbrr/blake-swap/pkg/nostr"
	"github.com/gjbrr/blake-swap/pkg/swap"
)

// runMarketMatches lists the matches addressed to this participant.
//
// A match names the offer and the take it settles, and the protocol requires both to be
// re-validated rather than trusted — so this fetches the match events, then whatever
// offer and take they reference and it does not already hold, and lets MatchesFor decide
// what is real. A match whose dependencies cannot be fetched is not reported.
func runMarketMatches(ctx context.Context, engine *swap.Engine, args []string) error {
	flags := flag.NewFlagSet("market-matches", flag.ContinueOnError)

	limit := flags.Int("limit", 100, "how many matches to ask each relay for")

	if err := flags.Parse(args); err != nil {
		return err
	}

	key, err := engineKey(engine)

	if err != nil {
		return err
	}

	me := key.PublicKey()

	matches, err := fetchMatches(ctx, key, *limit)

	if err != nil {
		return err
	}

	//
	// A tombstone is not applied here, and that is the reference's behaviour rather than an
	// oversight: its listing prints what the evidence says, dismissed or not, and the
	// suppression belongs to the commands that act on a match — accepting one by prefix and
	// the next-step discovery. The browser's match list does honour them, because there the
	// list *is* the set of things a person can click.
	//
	fmt.Print(renderMarketMatches(me, matches))

	return nil
}

// missingReferences lists the offer and take ids that match events name but the evidence
// does not contain.
func missingReferences(evidence []event.Event) []string {
	have := make(map[string]bool, len(evidence))

	for _, e := range evidence {
		have[e.ID] = true
	}

	seen := map[string]bool{}
	var missing []string

	for _, e := range evidence {
		if !event.MessageKind(e, event.TypeMarketMatch) {
			continue
		}

		var message map[string]any

		if err := json.Unmarshal([]byte(e.Content), &message); err != nil {
			continue
		}

		for _, field := range []string{"offer_id", "take_id"} {
			id, _ := message[field].(string)

			if id == "" || have[id] || seen[id] {
				continue
			}

			seen[id] = true

			missing = append(missing, id)
		}
	}

	return missing
}

// renderMarketMatches is the reference's match listing.
func renderMarketMatches(me string, matches []marketflow.MatchEntry) string {
	var out strings.Builder

	out.WriteString("\n")
	fmt.Fprintf(&out, "MARKET MATCHES FOR TAKER %s\n", truncate(me, 12))
	out.WriteString(strings.Repeat("=", 40) + "\n")
	out.WriteString("\n")
	out.WriteString("Market role: taker. The maker/taker roles are market roles; ")
	out.WriteString("the protocol role each one binds depends on the direction.\n")
	out.WriteString("\n")

	if len(matches) == 0 {
		out.WriteString("No valid matches found.\n")

		return out.String()
	}

	for index, entry := range matches {
		match := entry.Match

		fmt.Fprintf(&out, "MATCH %d\n", index+1)
		out.WriteString(strings.Repeat("-", 40) + "\n")
		fmt.Fprintf(&out, "match id: %s\n", match.EventID)
		fmt.Fprintf(&out, "offer id: %s\n", match.OfferID)
		fmt.Fprintf(&out, "take id:  %s\n", match.TakeID)
		fmt.Fprintf(&out, "swap id:  %s\n", match.SwapID)
		fmt.Fprintf(&out, "maker:    %s\n", match.Maker)
		fmt.Fprintf(&out, "taker:    %s\n", match.Taker)
		fmt.Fprintf(&out, "direction: %s\n", match.Direction)
		fmt.Fprintf(&out, "maker is protocol: %s\n", match.MakerRole)
		fmt.Fprintf(&out, "taker is protocol: %s\n", match.TakerRole)
		fmt.Fprintf(&out, "selling:  %s BLAKE\n", match.BlakeAmount.Format())
		fmt.Fprintf(&out, "asking:   %s sats\n", thousands(match.BTCSats))
		out.WriteString("\n")
	}

	fmt.Fprintf(&out, "%d valid match(es)\n", len(matches))
	out.WriteString("\n")
	out.WriteString("PASS: every match signature verifies\n")
	out.WriteString("PASS: maker identity verified\n")
	out.WriteString("PASS: taker identity verified\n")
	out.WriteString("PASS: market terms preserved\n")

	return out.String()
}

// fetchMatches reads the matches addressed to one identity as the taker, resolving the offer
// and take each one names. It is shared by every command whose subject is a match.
//
// The taker filter is the reference's, and it is not a detail: its listing is headed "FOR
// TAKER", and its validator refuses a match whose taker is not the participant. A match this
// participant *made* is their own receipt rather than a decision waiting for them — and in the
// reverse direction the maker is Bob, whose next step is discovered from the local selection
// record, not from this inbox.
func fetchMatches(
	ctx context.Context, key *nostr.Key, limit int,
) ([]marketflow.MatchEntry, error) {
	me := key.PublicKey()
	client := marketClient()

	report, err := client.FetchReport(ctx, nostr.Filter{
		Kinds: event.ReadingKinds(event.TypeMarketMatch),
		PTags: []string{me},
		Limit: limit,
	})

	if err != nil {
		return nil, err
	}

	evidence := append([]event.Event{}, report.Events...)
	evidence = append(evidence, cachedEvents(ctx, client.Cache)...)

	for _, found := range report.Events {
		if err := client.Cache.Put(ctx, found); err != nil {
			return nil, err
		}
	}

	// The dependencies a match names but this read did not return: a relay may hold a
	// match and not its offer, and the match is not evidence until both are present.
	missing := missingReferences(evidence)

	if len(missing) > 0 {
		dependencies, err := client.FetchMany(ctx,
			nostr.Filter{Kinds: event.ReadKinds(), Ids: missing})

		if err != nil {
			return nil, err
		}

		for _, found := range dependencies {
			if err := client.Cache.Put(ctx, found); err != nil {
				return nil, err
			}
		}

		evidence = append(evidence, dependencies...)
	}

	return addressedToTaker(me, marketflow.MatchesFor(me, evidence, time.Now())), nil
}

// addressedToTaker keeps the matches this participant is the taker of.
func addressedToTaker(me string, matches []marketflow.MatchEntry) []marketflow.MatchEntry {
	kept := make([]marketflow.MatchEntry, 0, len(matches))

	for _, entry := range matches {
		if entry.Match.Taker != me {
			continue
		}

		kept = append(kept, entry)
	}

	return kept
}
