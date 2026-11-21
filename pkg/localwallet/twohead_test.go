//go:build !js

package localwallet

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"git.smesh.lol/tinywallet/pkg/domain"
	"git.smesh.lol/tinywallet/pkg/script"
	"github.com/gjbrr/blake-swap/internal/rigtest"
	"github.com/gjbrr/blake-swap/pkg/amount"
	"github.com/gjbrr/blake-swap/pkg/chain"
	"github.com/gjbrr/blake-swap/pkg/contract"
	"github.com/gjbrr/blake-swap/pkg/coord"
	"github.com/gjbrr/blake-swap/pkg/fund"
	"github.com/gjbrr/blake-swap/pkg/model"
	"github.com/gjbrr/blake-swap/pkg/state"
	"github.com/gjbrr/blake-swap/pkg/store"
	"github.com/gjbrr/blake-swap/pkg/swap"
)

type twoHeadIdentity struct{ key string }

func (i twoHeadIdentity) PublicKey() string { return i.key }

// twoHeadSpool is the file transport's mailbox, with every message kept for
// the no-secret assertion.
type twoHeadSpool struct {
	mu    sync.Mutex
	queue map[string][]*store.Message
	all   []*store.Message
}

func newTwoHeadSpool() *twoHeadSpool {
	return &twoHeadSpool{queue: map[string][]*store.Message{}}
}

func (s *twoHeadSpool) SendMessage(_ context.Context, swapID, kind, sender string, body map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	message := &store.Message{Kind: kind, Sender: sender, Body: body}
	key := swapID + "\x00" + kind
	s.queue[key] = append(s.queue[key], message)
	s.all = append(s.all, message)

	return nil
}

func (s *twoHeadSpool) ReceiveMessage(_ context.Context, swapID, kind string) (*store.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := swapID + "\x00" + kind
	queue := s.queue[key]

	if len(queue) == 0 {
		return nil, fmt.Errorf("no %s message", kind)
	}

	message := queue[0]
	s.queue[key] = queue[1:]

	return message, nil
}

func twoHeadNode(t *testing.T, rig *rigtest.Rig, name chain.Chain) *chain.Node {
	t.Helper()

	datadir, port := rig.BTCDatadir, 18443

	if name == chain.Blake {
		datadir, port = rig.BlakeDatadir, 19443
	}

	cookie, err := os.ReadFile(filepath.Join(datadir, "regtest", ".cookie"))

	if err != nil {
		t.Fatalf("%s cookie: %v", name, err)
	}

	user, password, ok := strings.Cut(strings.TrimSpace(string(cookie)), ":")

	if !ok {
		t.Fatalf("%s cookie is malformed", name)
	}

	node, err := chain.New(name, chain.Config{
		URL:                 fmt.Sprintf("http://127.0.0.1:%d", port),
		User:                user,
		Password:            password,
		TimeoutMilliseconds: 30_000,
	})

	if err != nil {
		t.Fatalf("%s node: %v", name, err)
	}

	return node
}

func twoHeadEngine(
	t *testing.T, rig *rigtest.Rig, dom *domain.Domain,
	identity twoHeadIdentity, transport *coord.FileTransport, role string,
) *swap.Engine {
	t.Helper()

	blake := twoHeadNode(t, rig, chain.Blake)
	btc := twoHeadNode(t, rig, chain.BTC)

	engine := swap.NewEngine(
		store.NewMemory(),
		fund.NewMemStore(),
		New(blake, NewDirect(dom)),
		New(btc, NewDirect(dom)),
	)
	engine.Identity = identity
	engine.Transport = transport
	engine.Role = role

	return engine
}

// twoHeadWatch adds the counterparty's contract to a wallet's own watch set.
//
// The funder watches its contract through ImportDescriptor; the receiver has to
// watch the same script once the funding is announced, or its wallet cannot see
// the outpoint it is about to claim.
func twoHeadWatch(
	t *testing.T, ctx context.Context, dom *domain.Domain, node contract.Node,
	record *model.Swap, ch chain.Chain,
) {
	t.Helper()

	derived, err := contract.Derive(ctx, node, record, ch)

	if err != nil {
		t.Fatalf("derive %s contract: %v", ch, err)
	}

	terms, err := ParseDescriptor(derived.Descriptor)

	if err != nil {
		t.Fatalf("parse %s descriptor: %v", ch, err)
	}

	witness, err := script.HTLC(terms.Claimer, terms.Refunder, terms.SecretHash, terms.Locktime)

	if err != nil {
		t.Fatalf("script %s: %v", ch, err)
	}

	t.Logf("%s watch address=%s output=%x", ch, derived.Address, script.P2WSH(witness))

	if err := NewDirect(dom).Watch(ctx, string(ch), script.P2WSH(witness)); err != nil {
		t.Fatalf("watch %s: %v", ch, err)
	}
}

// twoHeadLightEngine is the T1.5 arrangement: the same engine over the
// domain-backed LightChain instead of a *chain.Node.
func twoHeadLightEngine(
	t *testing.T, rig *rigtest.Rig, dom *domain.Domain,
	identity twoHeadIdentity, transport *coord.FileTransport, role string,
) *swap.Engine {
	t.Helper()

	light := func(name string) *LightChain {
		return &LightChain{
			ChainName:  name,
			HRP:        "bcrt",
			Client:     regtestChain{t: t, rig: rig, chain: name},
			Wallet:     dom,
			WalletName: name,
		}
	}

	engine := swap.NewEngine(
		store.NewMemory(),
		fund.NewMemStore(),
		New(light("blake"), NewDirect(dom)),
		New(light("btc"), NewDirect(dom)),
	)
	engine.Identity = identity
	engine.Transport = transport
	engine.Role = role

	return engine
}

// TestTwoHeadLocalWalletExchange is T1.3: two tinywallet-backed heads, one
// offer, one take, both fundings, both claims and Complete, over the regtest
// rig and the file transport.
func TestTwoHeadLocalWalletExchange(t *testing.T) {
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

	aliceEngine := twoHeadEngine(t, rig, aliceDom, aliceID,
		&coord.FileTransport{Spool: spool, Sender: aliceID.PublicKey()}, store.Alice)
	bobEngine := twoHeadEngine(t, rig, bobDom, bobID,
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

	// BLAKE leg.
	blakeFunding, err := aliceEngine.FundBlake(ctx, swapID)

	if err != nil {
		t.Fatalf("fund blake: %v", err)
	}

	t.Logf("blake funding %s:%d pending=%v", blakeFunding.TxID, blakeFunding.Vout, blakeFunding.Pending)

	rig.Mine(t, "blake", "alice", 1)
	headlessSync(t, aliceDom, "blake")

	// The first call broadcasts; SyncFunding adopts the confirmed outpoint and
	// advances OFFERED -> BLAKE_FUNDED without needing wallet send history.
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

	// BTC leg.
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

	aliceCoins, _ := NewDirect(aliceDom).Coins(ctx, "btc")

	for _, coin := range aliceCoins {
		t.Logf("alice btc coin %s:%d value=%d script=%x", coin.TxID, coin.Vout, coin.Value, coin.Script)
	}

	t.Logf("bob btc funding %s:%d address=%s", btcFunding.TxID, btcFunding.Vout, btcFunding.Address)

	if out, err := aliceEngine.BTC.TxOut(ctx, btcFunding.TxID, btcFunding.Vout); err != nil {
		t.Logf("funding txout: %v", err)
	} else {
		t.Logf("funding script=%x address=%s", out.ScriptPubKey.Hex, out.ScriptPubKey.Address)
	}

	t.Logf("alice watches: %v", func() []string {
		var out []string
		watches, _ := aliceDom.Watches("btc")
		for _, w := range watches {
			out = append(out, fmt.Sprintf("%x", w))
		}
		return out
	}())

	// Alice claims BTC; Bob recovers the secret from the BTC witness.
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

	// Bob claims BLAKE with the recovered secret.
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

	t.Logf("alice state %s, bob state %s", aliceFinal.State, bobFinal.State)

	if aliceFinal.State != state.Complete {
		t.Fatalf("alice state = %s", aliceFinal.State)
	}

	if bobFinal.State != state.BlakeClaimed {
		t.Fatalf("bob state = %s", bobFinal.State)
	}

	// No message may carry the preimage. The public secret hash is expected;
	// the secret itself is not.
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

	t.Logf("messages: %d, alice btc %d, bob btc %d", len(spool.all),
		headlessCoins(t, aliceDom, "btc"), headlessCoins(t, bobDom, "btc"))
}
