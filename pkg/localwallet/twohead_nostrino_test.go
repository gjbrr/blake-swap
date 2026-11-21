//go:build !js

package localwallet

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	nchain "git.smesh.lol/nostrino/pkg/chain"
	"git.smesh.lol/nostrino/pkg/neutrino"
	"git.smesh.lol/nostrino/pkg/tunnel"
	"git.smesh.lol/tinywallet/pkg/domain"
	"git.smesh.lol/tinywallet/pkg/wallet"

	"github.com/gjbrr/blake-swap/internal/rigtest"
	"github.com/gjbrr/blake-swap/pkg/amount"
	swapchain "github.com/gjbrr/blake-swap/pkg/chain"
	"github.com/gjbrr/blake-swap/pkg/coord"
	"github.com/gjbrr/blake-swap/pkg/fund"
	"github.com/gjbrr/blake-swap/pkg/state"
	"github.com/gjbrr/blake-swap/pkg/store"
	"github.com/gjbrr/blake-swap/pkg/swap"
)

// nostrinoChainLink is one head's connection to one chain's gateway: the
// verified light client and the domain.Chain adapter over it.
type nostrinoChainLink struct {
	client  *neutrino.Client
	adapter *NostrinoChain
}

// nostrinoHead is one independent head: its own wallet store, its own two
// nostrino stores and keys, and its own tunnel to each gateway.
type nostrinoHead struct {
	dom  *domain.Domain
	link map[string]*nostrinoChainLink
}

// nostrinoGatewayURIs reads the connection strings a gateway printed. The test
// refuses to invent one: the URI names the gateway key and the relays, and a
// head that is not given them is not talking to the same back end.
func nostrinoGatewayURIs(t *testing.T) (string, string) {
	t.Helper()

	if os.Getenv("NOSTRINO_RIG") != "1" {
		t.Skip("NOSTRINO_RIG is not set, and this test needs the regtest rig")
	}

	btc := strings.TrimSpace(os.Getenv("NOSTRINO_BTC_URI"))
	blake := strings.TrimSpace(os.Getenv("NOSTRINO_BLAKE_URI"))

	if btc == "" || blake == "" {
		t.Skip("NOSTRINO_BTC_URI and NOSTRINO_BLAKE_URI are not set; run scripts/nostrino-two-head")
	}

	return btc, blake
}

// newNostrinoHead restores a seed into two wallets and connects each to its
// chain through the relay tunnel.
//
// The wallets are born at the current tip, which is the honest birthday for a
// restored seed in a test: the chain is already 26k/45k blocks long, and the
// money this test funds arrives after the birthday.
func newNostrinoHead(t *testing.T, btcURI, blakeURI, phrase string) *nostrinoHead {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	t.Cleanup(cancel)

	dom, _ := headlessDomain(t)

	head := &nostrinoHead{dom: dom, link: map[string]*nostrinoChainLink{}}

	for _, item := range []struct {
		name string
		uri  string
	}{
		{name: "btc", uri: btcURI},
		{name: "blake", uri: blakeURI},
	} {
		name, uri := item.name, item.uri

		profile, err := wallet.ProfileFor(name, "regtest")

		if err != nil {
			t.Fatalf("head %s profile: %v", name, err)
		}

		// Both regtest nodes share the network parameters of the regtest
		// profile. The XBT fork changes header rules only from its scheduled
		// height, far above this rig's tip.
		network, err := nchain.ByName("regtest")

		if err != nil {
			t.Fatalf("head %s chain: %v", name, err)
		}

		fileStore, err := neutrino.OpenFileStore(filepath.Join(t.TempDir(), name))

		if err != nil {
			t.Fatalf("head %s store: %v", name, err)
		}

		client, err := neutrino.New(neutrino.Config{
			Profile:               network,
			Store:                 fileStore,
			RequireCompactFilters: true,
			ReadTimeout:           120 * time.Second,
			Logf:                  t.Logf,
			Dial: func(ctx context.Context) (net.Conn, error) {
				return tunnel.DialURI(ctx, uri, tunnel.DialConfig{Chain: name})
			},
		})

		if err != nil {
			t.Fatalf("head %s client: %v", name, err)
		}

		if err := client.Connect(ctx); err != nil {
			t.Fatalf("head %s connect: %v", name, err)
		}

		adapter, err := NewNostrinoChain(client)

		if err != nil {
			t.Fatalf("head %s adapter: %v", name, err)
		}

		if err := dom.Add(name, domain.Link{Profile: profile, Client: adapter}); err != nil {
			t.Fatalf("head %s add: %v", name, err)
		}

		head.link[name] = &nostrinoChainLink{client: client, adapter: adapter}

		t.Cleanup(func() {
			_ = client.Close()
			_ = fileStore.Close()
		})
	}

	for _, name := range []string{"btc", "blake"} {
		if _, err := dom.Restore(name, phrase, "demo"); err != nil {
			t.Fatalf("head %s restore: %v", name, err)
		}
	}

	for _, name := range []string{"btc", "blake"} {
		position, err := head.link[name].adapter.Prepare()

		if err != nil {
			t.Fatalf("head %s prepare: %v", name, err)
		}

		if err := dom.SetFilterFrom(name, position.Tip); err != nil {
			t.Fatalf("head %s birthday: %v", name, err)
		}

		t.Logf("head %s: gateway tip %d, filter birthday %d", name, position.Tip, position.Tip)
	}

	// Park the cursor at the birthday before funding. The next sync downloads
	// only the blocks the funding creates.
	for _, name := range []string{"btc", "blake"} {
		nostrinoSync(t, head, name)
	}

	return head
}

// nostrinoSync walks a head's chain to its tip and scans the new filters.
func nostrinoSync(t *testing.T, head *nostrinoHead, name string) {
	t.Helper()

	report, err := head.dom.Sync(name, 0)

	if err != nil {
		t.Fatalf("%s sync: %v", name, err)
	}

	position, err := head.link[name].adapter.Position()

	if err != nil {
		t.Fatalf("%s position: %v", name, err)
	}

	t.Logf("%s sync: from=%d headers=%d filters=%d matched=%v new=%v",
		name, report.From, position.Tip, position.Filters, report.Matched, report.New)
}

// waitMempool waits until the node has accepted a broadcast transaction. A
// broadcast over the tunnel returns when the frame is sent, not when the node
// has it, so mining immediately can produce a block without the transaction
// and leave it in the mempool.
func waitMempool(t *testing.T, rig *rigtest.Rig, chainName, txid string) {
	t.Helper()

	deadline := time.Now().Add(30 * time.Second)

	for {
		if _, err := rig.NodeTry(t, chainName, "getmempoolentry", txid); err == nil {
			t.Logf("%s mempool has %s", chainName, txid)
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("%s: transaction %s did not reach the node's mempool", chainName, txid)
		}

		time.Sleep(100 * time.Millisecond)
	}
}

// nostrinoEngine is the swap engine a browser head builds: the domain-backed
// LightChain over the nostrino gateway, never a JSON-RPC node.
func nostrinoEngine(
	t *testing.T, head *nostrinoHead, identity twoHeadIdentity,
	transport *coord.FileTransport, role string,
) *swap.Engine {
	t.Helper()

	light := func(name string) *LightChain {
		return &LightChain{
			ChainName:  name,
			HRP:        "bcrt",
			Client:     head.link[name].adapter,
			Wallet:     head.dom,
			WalletName: name,
		}
	}

	engine := swap.NewEngine(
		store.NewMemory(),
		fund.NewMemStore(),
		New(light("blake"), NewDirect(head.dom)),
		New(light("btc"), NewDirect(head.dom)),
	)
	engine.Identity = identity
	engine.Transport = transport
	engine.Role = role

	return engine
}

// TestTwoHeadNostrinoExchange is the four-wallet end-to-end proof over the real
// chain-data path: two independent heads, each with a BTC and a BLAKE wallet,
// connected through a Nostr relay to a nostrino gateway in front of each node.
//
// Nothing in this test opens JSON-RPC to move wallet money. RPC funds the
// wallets and mines blocks; the wallets discover, sign and broadcast through
// the tunnel, and the two heads share only the relay and the swap messages.
func TestTwoHeadNostrinoExchange(t *testing.T) {
	rig := rigtest.Load(t)
	btcURI, blakeURI := nostrinoGatewayURIs(t)

	ctx := context.Background()

	const (
		alicePhrase = "zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo wrong"
		bobPhrase   = "letter advice cage absurd amount doctor acoustic avoid letter advice cage above"
	)

	t.Logf("btc gateway: %s", btcURI)
	t.Logf("blake gateway: %s", blakeURI)

	alice := newNostrinoHead(t, btcURI, blakeURI, alicePhrase)
	bob := newNostrinoHead(t, btcURI, blakeURI, bobPhrase)

	addresses := map[string]string{
		"alice-btc": headlessAddress(t, alice.dom, "btc"),
		"alice-xbt": headlessAddress(t, alice.dom, "blake"),
		"bob-btc":   headlessAddress(t, bob.dom, "btc"),
		"bob-xbt":   headlessAddress(t, bob.dom, "blake"),
	}

	t.Logf("addresses: alice-btc=%s alice-xbt=%s bob-btc=%s bob-xbt=%s",
		addresses["alice-btc"], addresses["alice-xbt"], addresses["bob-btc"], addresses["bob-xbt"])

	before := map[string]uint64{}

	for name, head := range map[string]*nostrinoHead{"alice": alice, "bob": bob} {
		for _, chain := range []string{"btc", "blake"} {
			before[name+"-"+chain] = headlessCoins(t, head.dom, chain)
		}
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

	t.Logf("heights after funding: btc=%d blake=%d", rig.HeightOf(t, "btc"), rig.HeightOf(t, "blake"))

	for _, head := range []*nostrinoHead{alice, bob} {
		for _, name := range []string{"btc", "blake"} {
			nostrinoSync(t, head, name)
		}
	}

	const (
		btcFunded   = uint64(1_000_000)
		blakeFunded = uint64(100_000_000)
	)

	for name, head := range map[string]*nostrinoHead{"alice": alice, "bob": bob} {
		if got := headlessCoins(t, head.dom, "btc") - before[name+"-btc"]; got != btcFunded {
			t.Fatalf("%s btc coins added = %d, want %d", name, got, btcFunded)
		}

		if got := headlessCoins(t, head.dom, "blake") - before[name+"-blake"]; got != blakeFunded {
			t.Fatalf("%s blake coins added = %d, want %d", name, got, blakeFunded)
		}
	}

	aliceID := twoHeadIdentity{key: strings.Repeat("11", 32)}
	bobID := twoHeadIdentity{key: strings.Repeat("22", 32)}

	spool := newTwoHeadSpool()

	aliceEngine := nostrinoEngine(t, alice, aliceID,
		&coord.FileTransport{Spool: spool, Sender: aliceID.PublicKey()}, store.Alice)
	bobEngine := nostrinoEngine(t, bob, bobID,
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

	// BLAKE leg: Alice funds through her gateway, the block is mined, and her
	// wallet finds the funding output in a compact filter served over the relay.
	blakeFunding, err := aliceEngine.FundBlake(ctx, swapID)

	if err != nil {
		t.Fatalf("fund blake: %v", err)
	}

	t.Logf("blake funding %s:%d pending=%v", blakeFunding.TxID, blakeFunding.Vout, blakeFunding.Pending)
	waitMempool(t, rig, "blake", blakeFunding.TxID)
	rig.Mine(t, "blake", "alice", 1)
	nostrinoSync(t, alice, "blake")

	if _, err := aliceEngine.SyncFunding(ctx, swapID); err != nil {
		t.Fatalf("sync blake funding: %v", err)
	}

	if _, err := aliceEngine.AnnounceBlakeFunding(ctx, swapID); err != nil {
		t.Fatalf("announce blake funding: %v", err)
	}

	// Bob's chain cursor has to pass the funding block before his wallet can
	// answer for the HTLC output; the relay does not push it to him.
	nostrinoSync(t, bob, "blake")

	if _, err := bobEngine.ReceiveBlakeFunding(ctx, swapID); err != nil {
		t.Fatalf("receive blake funding: %v", err)
	}

	bobRecord, err := bobEngine.Show(ctx, swapID)

	if err != nil {
		t.Fatal(err)
	}

	twoHeadWatch(t, ctx, bob.dom, bobEngine.Blake, bobRecord, swapchain.Blake)
	bobWatchSync(t, bob, "blake")

	// BTC leg: Bob funds through his gateway.
	btcFunding, err := bobEngine.FundBTC(ctx, swapID)

	if err != nil {
		t.Fatalf("fund btc: %v", err)
	}

	t.Logf("btc funding %s:%d pending=%v", btcFunding.TxID, btcFunding.Vout, btcFunding.Pending)
	waitMempool(t, rig, "btc", btcFunding.TxID)
	rig.Mine(t, "btc", "alice", 1)
	nostrinoSync(t, bob, "btc")

	if _, err := bobEngine.SyncFunding(ctx, swapID); err != nil {
		t.Fatalf("sync btc funding: %v", err)
	}

	if _, err := bobEngine.AnnounceBTCFunding(ctx, swapID); err != nil {
		t.Fatalf("announce btc funding: %v", err)
	}

	nostrinoSync(t, alice, "btc")

	if _, err := aliceEngine.ReceiveBTCFunding(ctx, swapID); err != nil {
		t.Fatalf("receive btc funding: %v", err)
	}

	aliceRecord, err := aliceEngine.Show(ctx, swapID)

	if err != nil {
		t.Fatal(err)
	}

	twoHeadWatch(t, ctx, alice.dom, aliceEngine.BTC, aliceRecord, swapchain.BTC)
	bobWatchSync(t, alice, "btc")

	// Alice claims BTC; Bob recovers the secret from the witness.
	btcClaim, err := aliceEngine.ClaimBTC(ctx, swapID)

	if err != nil {
		t.Fatalf("claim btc: %v", err)
	}

	t.Logf("btc claim %s pending=%v", btcClaim.TxID, btcClaim.Pending)
	waitMempool(t, rig, "btc", btcClaim.TxID)
	rig.Mine(t, "btc", "alice", 1)
	nostrinoSync(t, alice, "btc")
	nostrinoSync(t, bob, "btc")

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
	waitMempool(t, rig, "blake", blakeClaim.TxID)
	rig.Mine(t, "blake", "alice", 1)
	nostrinoSync(t, alice, "blake")
	nostrinoSync(t, bob, "blake")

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
		headlessCoins(t, alice.dom, "btc"), headlessCoins(t, bob.dom, "btc"))
}

// bobWatchSync syncs after a watch is added: the receiver's wallet has to see
// the counterparty contract before it can claim it.
func bobWatchSync(t *testing.T, head *nostrinoHead, name string) {
	t.Helper()

	nostrinoSync(t, head, name)
}
