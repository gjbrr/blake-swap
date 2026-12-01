// Package vectors builds the fixed message set that a second implementation has to
// reproduce byte for byte.
//
// A specification describes what a client should emit; a vector makes it checkable.
// Every message here is built from fixed keys, fixed times and a fixed secret hash, so
// its content, its tags and its event id are all determined. Two clients that emit the
// same bytes produce the same ids; a field name, a key order, an amount rendering or a
// tag that only one of them emits changes the id, and the comparison fails before any
// money exists.
//
// The signatures are not part of the comparison: a BIP-340 signature may use
// auxiliary randomness, and the id is what identifies the event.
package vectors

import (
	"fmt"
	"strings"
	"time"

	"github.com/gjbrr/blake-swap/pkg/amount"
	"github.com/gjbrr/blake-swap/pkg/event"
	"github.com/gjbrr/blake-swap/pkg/market"
	"github.com/gjbrr/blake-swap/pkg/marketflow"
	"github.com/gjbrr/blake-swap/pkg/nostr"
	"github.com/gjbrr/blake-swap/pkg/wire"
)

// The fixed inputs. Every one of them is a decision a second implementation has to
// make the same way, which is why they are here rather than in each test.
const (
	// SwapID is the deal id: twelve lowercase hex characters, used as the listing's
	// `d`, the settlement `d` and the swap id.
	SwapID = "0123456789ab"
	// CreatedAt is the deal's clock. Every event in the set is dated from it.
	CreatedAt = int64(1_700_000_000)
	// SecretHash is the HTLC hash the offer commits to. The secret is not here: it
	// never travels on the wire, which is a rule the vectors have to obey too.
	SecretHash = "3333333333333333333333333333333333333333333333333333333333333333"
	// AliceSecret and BobSecret derive the two identities.
	AliceSecret = "1111111111111111111111111111111111111111111111111111111111111111"
	BobSecret   = "2222222222222222222222222222222222222222222222222222222222222222"
)

// Message is one vector: the event a client must produce, and the id that proves it.
type Message struct {
	// Type is the settlement or market message type.
	Type string `json:"type"`
	// Kind is the Nostr kind the message is published as.
	Kind uint16 `json:"kind"`
	// DealID is the `d` tag.
	DealID string `json:"d"`
	// Expiration is the unix second the message stops mattering.
	Expiration int64 `json:"expiration"`
	// Author is the signing identity's public key.
	Author string `json:"author"`
	// Content is the canonical JSON inside the event.
	Content string `json:"content"`
	// EventID is the id the signed event must have.
	EventID string `json:"event_id"`
}

// Set is every vector, with the keys needed to build them.
type Set struct {
	Protocol string `json:"protocol"`
	Version  string `json:"version"`
	// Notes are the rules a reader has to know to use the file.
	Notes      []string          `json:"notes"`
	Identities map[string]string `json:"identities"`
	Settlement []Message         `json:"settlement"`
	Market     []Message         `json:"market"`
}

// Build returns the set. It has no inputs on purpose: a vector with an argument is not
// a vector.
func Build() (*Set, error) {
	alice, err := nostr.NewKey(AliceSecret)
	if err != nil {
		return nil, err
	}

	bob, err := nostr.NewKey(BobSecret)
	if err != nil {
		return nil, err
	}

	set := &Set{
		Protocol: "blake-swap",
		Version:  "2",
		Notes: []string{
			"Signatures are not compared: a BIP-340 signature may use auxiliary randomness. The event id is.",
			"Every event is the addressable kind; the kind-1 twin is the same content in the old envelope and is not listed.",
			"secret_hex is forbidden on the wire: the secret never travels, and a vector that carried it would be a counterexample.",
			"Amounts are decimal strings, never floats, never finer than one base unit.",
		},
		Identities: map[string]string{
			"alice_nostr": alice.Public,
			"bob_nostr":   bob.Public,
		},
	}

	offer := map[string]any{
		"type":                         "offer",
		"swap_id":                      SwapID,
		"blake_amount":                 "0.01",
		"btc_sats":                     int64(25_000),
		"secret_hash":                  SecretHash,
		"created_at":                   CreatedAt,
		"blake_timeout":                int64(900_600),
		"btc_timeout":                  int64(900_000),
		"blake_alice_pub":              "02" + strings.Repeat("44", 32),
		"btc_alice_pub":                "03" + strings.Repeat("55", 32),
		"timeout_policy_version":       "1.5",
		"btc_timeout_window_seconds":   int64(3_600),
		"blake_timeout_window_seconds": int64(7_200),
		"bob_recovery_seconds":         int64(3_600),
	}

	accept := map[string]any{
		"type":          "accept",
		"swap_id":       SwapID,
		"secret_hash":   SecretHash,
		"blake_bob_pub": "02" + strings.Repeat("66", 32),
		"btc_bob_pub":   "03" + strings.Repeat("77", 32),
	}

	fundedBlake := map[string]any{
		"type":               "blake-funded",
		"swap_id":            SwapID,
		"secret_hash":        SecretHash,
		"blake_amount":       "0.01",
		"blake_timeout":      int64(900_600),
		"blake_funding_txid": strings.Repeat("88", 32),
		"blake_funding_vout": int64(0),
	}

	fundedBTC := map[string]any{
		"type":             "btc-funded",
		"swap_id":          SwapID,
		"secret_hash":      SecretHash,
		"btc_sats":         int64(25_000),
		"btc_timeout":      int64(900_000),
		"btc_funding_txid": strings.Repeat("99", 32),
		"btc_funding_vout": int64(1),
	}

	claimedBTC := map[string]any{
		"type":                "btc-claimed",
		"swap_id":             SwapID,
		"secret_hash":         SecretHash,
		"btc_claim_txid":      strings.Repeat("aa", 32),
		"btc_claim_blockhash": strings.Repeat("bb", 32),
	}

	claimedBlake := map[string]any{
		"type":                  "blake-claimed",
		"swap_id":               SwapID,
		"secret_hash":           SecretHash,
		"blake_claim_txid":      strings.Repeat("cc", 32),
		"blake_claim_blockhash": strings.Repeat("dd", 32),
	}

	refundedBTC := map[string]any{
		"type":                 "btc-refunded",
		"swap_id":              SwapID,
		"secret_hash":          SecretHash,
		"btc_refund_txid":      strings.Repeat("ee", 32),
		"btc_refund_blockhash": strings.Repeat("ff", 32),
	}

	//
	// The expiry of a settlement message is the deal's last timeout, which is
	// created_at plus the BLAKE window. Claims and refunds are a courtesy week from
	// their own publication, and they are dated later than the funding they report.
	//
	dealExpiry := CreatedAt + 7_200

	settlements := []struct {
		body   map[string]any
		key    *nostr.Key
		at     int64
		kind   wire.Kind
		expiry int64
	}{
		{offer, alice, CreatedAt, wire.KindOffer, dealExpiry},
		{accept, bob, CreatedAt + 60, wire.KindAccept, dealExpiry},
		{fundedBlake, alice, CreatedAt + 120, wire.KindBlakeFunded, dealExpiry},
		{fundedBTC, bob, CreatedAt + 180, wire.KindBTCFunded, dealExpiry},
		{claimedBTC, alice, CreatedAt + 240, wire.KindBTCCLaimed, CreatedAt + 240 + 7*24*60*60},
		{claimedBlake, bob, CreatedAt + 300, wire.KindBlakeClaimed, CreatedAt + 300 + 7*24*60*60},
		{refundedBTC, bob, CreatedAt + 360, wire.KindBTCRefunded, CreatedAt + 360 + 7*24*60*60},
	}

	for _, settlement := range settlements {
		if _, err := wire.Validate(settlement.body, &settlement.kind); err != nil {
			return nil, fmt.Errorf("%s vector is not a valid %s: %w", settlement.kind,
				settlement.kind, err)
		}

		built, err := nostr.BuildCoordinationEvent(
			settlement.key, SwapID, string(settlement.kind), settlement.body,
			nostr.BuildOptions{
				Mode:       nostr.ModeOff,
				CreatedAt:  settlement.at,
				Expiration: settlement.expiry,
			})
		if err != nil {
			return nil, err
		}

		set.Settlement = append(set.Settlement, describe(string(settlement.kind), built))
	}

	listing, _, err := marketflow.BuildOffer(alice, marketflow.BuildOfferOptions{
		BlakeAmount: amount.Blake(1_000_000),
		BTCSats:     25_000,
		Minutes:     60,
		Direction:   market.BlakeForBTC,
		CreatedAt:   CreatedAt,
		DealID:      SwapID,
		Nonce:       "8899aabbccddeeff",
	})
	if err != nil {
		return nil, err
	}

	set.Market = append(set.Market, describe(event.TypeMarketOffer, listing))

	listed, err := marketflow.ParseOffer(listing, time.Unix(CreatedAt+1, 0))
	if err != nil {
		return nil, err
	}

	take, parsedTake, err := marketflow.BuildTake(bob, marketflow.BuildTakeOptions{
		Offer:     *listed,
		CreatedAt: CreatedAt + 60,
		Nonce:     "0011223344556677",
	})
	if err != nil {
		return nil, err
	}

	set.Market = append(set.Market, describe(event.TypeMarketTake, take))

	match, _, err := marketflow.BuildMatch(alice, marketflow.BuildMatchOptions{
		Offer:       *listed,
		OfferEvent:  listing,
		TakeEvent:   take,
		Taker:       &parsedTake,
		SwapID:      SwapID,
		BlakeAmount: listed.BlakeAmount,
		BTCSats:     listed.BTCSats,
		Expiration:  dealExpiry,
		CreatedAt:   CreatedAt + 120,
	})
	if err != nil {
		return nil, err
	}

	set.Market = append(set.Market, describe(event.TypeMarketMatch, match))

	cancel, _, err := marketflow.BuildCancel(alice, marketflow.BuildCancelOptions{
		OfferID:   listing.ID,
		DealID:    SwapID,
		ExpiresAt: listed.ExpiresAt,
		CreatedAt: CreatedAt + 3600,
	})
	if err != nil {
		return nil, err
	}

	set.Market = append(set.Market, describe(event.TypeMarketCancel, cancel))

	return set, nil
}

// describe reduces one signed event to the facts a second implementation must match.
func describe(messageType string, built event.Event) Message {
	dealID, _ := built.TagValue(event.TagSwapID)
	expiration, _ := event.Expiration(built)

	return Message{
		Type:       messageType,
		Kind:       built.Kind,
		DealID:     dealID,
		Expiration: expiration,
		Author:     built.Pubkey,
		Content:    built.Content,
		EventID:    built.ID,
	}
}
