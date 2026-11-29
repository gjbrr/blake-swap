package worker

import (
	"testing"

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
