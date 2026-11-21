//go:build !js

package localwallet

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"strings"
	"testing"

	"git.smesh.lol/tinywallet/pkg/domain"
	"github.com/gjbrr/blake-swap/internal/rigtest"
	"github.com/gjbrr/blake-swap/pkg/amount"
	"github.com/gjbrr/blake-swap/pkg/chain"
	"github.com/gjbrr/blake-swap/pkg/coord"
	"github.com/gjbrr/blake-swap/pkg/state"
	"github.com/gjbrr/blake-swap/pkg/store"
	"github.com/gjbrr/blake-swap/pkg/swap"
)

// TestTwoHeadLightChainExchange is the T1.5 smoke: the T1.3 exchange with the
// *chain.Node replaced by LightChain. The only chain path left is the
// tinywallet domain and the nostrino chain client.
func TestTwoHeadLightChainExchange(t *testing.T) {
	rig := rigtest.Load(t)
	ctx := context.Background()

	const (
		alicePhrase = "zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo wrong"
		bobPhrase   = "letter advice cage absurd amount doctor acoustic avoid letter advice cage above"
	)

	aliceDom, _ := headlessDomain(t)
	bobDom, _ := headlessDomain(t)

	headlessAddChains(t, aliceDom, rig)
	headlessAddChains(t, bobDom, rig)

	for _, item := range []struct {
		dom    *domain.Domain
		phrase string
	}{
		{aliceDom, alicePhrase},
		{bobDom, bobPhrase},
	} {
		for _, name := range []string{"btc", "blake"} {
			if _, err := item.dom.Restore(name, item.phrase, "demo"); err != nil {
				t.Fatal(err)
			}
		}
	}

	addresses := map[string]string{
		"alice-btc": headlessAddress(t, aliceDom, "btc"),
		"alice-xbt": headlessAddress(t, aliceDom, "blake"),
		"bob-btc":   headlessAddress(t, bobDom, "btc"),
		"bob-xbt":   headlessAddress(t, bobDom, "blake"),
	}

	for _, item := range []struct {
		chain, address, amount string
	}{
		{"btc", addresses["alice-btc"], "0.01"},
		{"btc", addresses["bob-btc"], "0.01"},
		{"blake", addresses["alice-xbt"], "1.0"},
		{"blake", addresses["bob-xbt"], "1.0"},
	} {
		headlessFaucet(t, rig, item.chain, item.address, item.amount)
	}

	for _, dom := range []*domain.Domain{aliceDom, bobDom} {
		for _, name := range []string{"btc", "blake"} {
			headlessSync(t, dom, name)
		}
	}

	aliceID := twoHeadIdentity{key: strings.Repeat("11", 32)}
	bobID := twoHeadIdentity{key: strings.Repeat("22", 32)}

	spool := newTwoHeadSpool()

	aliceEngine := twoHeadLightEngine(t, rig, aliceDom, aliceID,
		&coord.FileTransport{Spool: spool, Sender: aliceID.PublicKey()}, store.Alice)
	bobEngine := twoHeadLightEngine(t, rig, bobDom, bobID,
		&coord.FileTransport{Spool: spool, Sender: bobID.PublicKey()}, store.Bob)

	heightBlake := rig.HeightOf(t, "blake")
	heightBTC := rig.HeightOf(t, "btc")

	created, err := aliceEngine.New(ctx, swap.NewRequest{
		BlakeAmount:  amount.Blake(10_000_000),
		BTCSats:      25_000,
		BlakeTimeout: heightBlake + 80,
		BTCTimeout:   heightBTC + 40,
		NostrBobPub:  bobID.PublicKey(),
		Random:       rand.Reader,
	})

	if err != nil {
		t.Fatalf("new: %v", err)
	}

	swapID := created.Swap.SwapID

	if _, err := aliceEngine.PublishOffer(ctx, swapID); err != nil {
		t.Fatalf("publish offer: %v", err)
	}

	blakeAmount := amount.Blake(10_000_000)
	sats := int64(25_000)

	if _, err := bobEngine.AcceptOffer(ctx, swap.AcceptRequest{
		SwapID:              swapID,
		ExpectedAlicePub:    aliceID.PublicKey(),
		ExpectedBlakeAmount: &blakeAmount,
		ExpectedBTCSats:     &sats,
	}); err != nil {
		t.Fatalf("accept offer: %v", err)
	}

	if _, err := aliceEngine.ReceiveAccept(ctx, swapID); err != nil {
		t.Fatalf("receive accept: %v", err)
	}

	// Alice funds BLAKE through the domain-backed chain client.
	blakeFunding, err := aliceEngine.FundBlake(ctx, swapID)

	if err != nil {
		t.Fatalf("fund blake: %v", err)
	}

	t.Logf("blake funding %s:%d pending=%v", blakeFunding.TxID, blakeFunding.Vout, blakeFunding.Pending)

	rig.Mine(t, "blake", "alice", 1)
	headlessSync(t, aliceDom, "blake")

	if _, err := aliceEngine.SyncFunding(ctx, swapID); err != nil {
		t.Fatalf("sync blake funding: %v", err)
	}

	if _, err := aliceEngine.AnnounceBlakeFunding(ctx, swapID); err != nil {
		t.Fatalf("announce blake funding: %v", err)
	}

	if _, err := bobEngine.ReceiveBlakeFunding(ctx, swapID); err != nil {
		t.Fatalf("receive blake funding: %v", err)
	}

	bobRecord, err := bobEngine.Show(ctx, swapID)

	if err != nil {
		t.Fatal(err)
	}

	twoHeadWatch(t, ctx, bobDom, bobEngine.Blake, bobRecord, chain.Blake)
	headlessSync(t, bobDom, "blake")

	// Bob funds BTC; Alice watches the contract before its first sync.
	btcFunding, err := bobEngine.FundBTC(ctx, swapID)

	if err != nil {
		t.Fatalf("fund btc: %v", err)
	}

	t.Logf("btc funding %s:%d pending=%v", btcFunding.TxID, btcFunding.Vout, btcFunding.Pending)

	rig.Mine(t, "btc", "alice", 1)
	headlessSync(t, bobDom, "btc")

	if _, err := bobEngine.SyncFunding(ctx, swapID); err != nil {
		t.Fatalf("sync btc funding: %v", err)
	}

	if _, err := bobEngine.AnnounceBTCFunding(ctx, swapID); err != nil {
		t.Fatalf("announce btc funding: %v", err)
	}

	if _, err := aliceEngine.ReceiveBTCFunding(ctx, swapID); err != nil {
		t.Fatalf("receive btc funding: %v", err)
	}

	aliceRecord, err := aliceEngine.Show(ctx, swapID)

	if err != nil {
		t.Fatal(err)
	}

	twoHeadWatch(t, ctx, aliceDom, aliceEngine.BTC, aliceRecord, chain.BTC)
	headlessSync(t, aliceDom, "btc")

	// Alice claims BTC through the local spend.
	btcClaim, err := aliceEngine.ClaimBTC(ctx, swapID)

	if err != nil {
		t.Fatalf("claim btc: %v", err)
	}

	t.Logf("btc claim %s pending=%v", btcClaim.TxID, btcClaim.Pending)

	rig.Mine(t, "btc", "alice", 1)
	headlessSync(t, aliceDom, "btc")
	headlessSync(t, bobDom, "btc")

	if _, err := aliceEngine.SyncSettlement(ctx, swapID); err != nil {
		t.Fatalf("sync btc settlement: %v", err)
	}

	if _, err := aliceEngine.AnnounceBTCCLaimed(ctx, swapID); err != nil {
		t.Fatalf("announce btc claimed: %v", err)
	}

	if _, err := bobEngine.ReceiveBTCCLaimed(ctx, swapID); err != nil {
		t.Fatalf("receive btc claimed: %v", err)
	}

	if _, err := bobEngine.ExtractSecret(ctx, swapID); err != nil {
		t.Fatalf("extract secret: %v", err)
	}

	// Bob claims BLAKE with the preimage read from the BTC witness.
	blakeClaim, err := bobEngine.ClaimBlake(ctx, swapID)

	if err != nil {
		t.Fatalf("claim blake: %v", err)
	}

	t.Logf("blake claim %s pending=%v", blakeClaim.TxID, blakeClaim.Pending)

	rig.Mine(t, "blake", "alice", 1)
	headlessSync(t, aliceDom, "blake")
	headlessSync(t, bobDom, "blake")

	if _, err := bobEngine.SyncSettlement(ctx, swapID); err != nil {
		t.Fatalf("sync blake settlement: %v", err)
	}

	if _, err := bobEngine.AnnounceBlakeClaimed(ctx, swapID); err != nil {
		t.Fatalf("announce blake claimed: %v", err)
	}

	if _, err := aliceEngine.ReceiveBlakeClaimed(ctx, swapID); err != nil {
		t.Fatalf("receive blake claimed: %v", err)
	}

	if err := aliceEngine.Complete(ctx, swapID); err != nil {
		t.Fatalf("complete: %v", err)
	}

	aliceFinal, err := aliceEngine.Show(ctx, swapID)

	if err != nil {
		t.Fatal(err)
	}

	bobFinal, err := bobEngine.Show(ctx, swapID)

	if err != nil {
		t.Fatal(err)
	}

	t.Logf("light: alice state %s, bob state %s, messages %d", aliceFinal.State, bobFinal.State, len(spool.all))

	if aliceFinal.State != state.Complete {
		t.Fatalf("alice state = %s", aliceFinal.State)
	}

	if bobFinal.State != state.BlakeClaimed {
		t.Fatalf("bob state = %s", bobFinal.State)
	}

	if created.Swap.SecretHex == nil {
		t.Fatal("the creator has no secret")
	}

	secretHex := *created.Swap.SecretHex

	for _, message := range spool.all {
		body, err := json.Marshal(message.Body)

		if err != nil {
			t.Fatal(err)
		}

		if strings.Contains(string(body), secretHex) {
			t.Fatalf("%s message leaked the preimage: %s", message.Kind, body)
		}

		if strings.Contains(string(body), "secret_hex") {
			t.Fatalf("%s message has a secret_hex field: %s", message.Kind, body)
		}
	}

}
