package worker

import (
	"testing"

	"git.smesh.lol/nostrino/pkg/chain"
	"git.smesh.lol/tinywallet/pkg/mnemonic"
	"git.smesh.lol/tinywallet/pkg/wallet"
)

// TestTwoChainsOnePhraseGiveDifferentAddresses: the head derives a wallet per chain from
// the phrase in that chain's field. Two chains from one phrase must still land on different
// addresses, and the only thing that makes that true is each wallet taking its coin type
// from the chain's own profile rather than from the network.
//
// This is the regression test for a head whose two wallet cards showed the same address on
// BTC and BLAKE.
func TestTwoChainsOnePhraseGiveDifferentAddresses(t *testing.T) {
	const phrase = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"

	seed, err := mnemonic.Seed(phrase, "")

	if err != nil {
		t.Fatalf("seed = %v", err)
	}

	addressOf := func(chain string) string {
		profile, err := wallet.ProfileFor(chain, chainProfileName(chain, "mainnet"))

		if err != nil {
			t.Fatalf("%s profile = %v", chain, err)
		}

		w, err := wallet.New(seed, profile)

		if err != nil {
			t.Fatalf("%s wallet = %v", chain, err)
		}

		address, err := w.Address(false, 0)

		if err != nil {
			t.Fatalf("%s address = %v", chain, err)
		}

		return address.Text
	}

	btc := addressOf("btc")
	blake := addressOf("blake")

	if btc == blake {
		t.Fatalf("both chains derived %q from one phrase", btc)
	}

	// The prefix is part of the address: a BLAKE address must not present itself as a
	// mainnet Bitcoin address, or a wallet sending to it sends to the wrong chain.
	if btc[:3] != "bc1" {
		t.Fatalf("btc address = %q, want a bc1 address", btc)
	}
}

// TestCacheTagIsTheProfileName: the filter cache is tagged with the chain profile's own name,
// and the head asks with whatever chainProfileName gives for the app's chain and network. Those
// are two different spellings for the same chain wherever the application abbreviates: the
// application calls the fork "blake" and the profile is "xbt", and a testnet head names
// "testnet" while the profile is "testnet3".
//
// Resolving the alias before the cache is asked for keeps one spelling in the tags. This pins
// the invariant so a new network name cannot quietly make the cache unreachable.
func TestCacheTagIsTheProfileName(t *testing.T) {
	cases := []struct{ app, network, want string }{
		{"btc", "mainnet", "btc"},
		{"blake", "mainnet", "xbt"},
		{"btc", "regtest", "regtest"},
		{"blake", "regtest", "regtest"},
		{"btc", "testnet", "testnet3"},
	}

	for _, tc := range cases {
		profile, err := chain.ByName(chainProfileName(tc.app, tc.network))
		if err != nil {
			t.Fatalf("%s on %s: %v", tc.app, tc.network, err)
		}

		if profile.Name != tc.want {
			t.Fatalf("%s on %s resolves to profile %q, want %q", tc.app, tc.network, profile.Name, tc.want)
		}
	}
}
