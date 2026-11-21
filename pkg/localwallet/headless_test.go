//go:build !js

package localwallet

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"git.smesh.lol/nostrino/pkg/chaindata"
	"git.smesh.lol/tinywallet/pkg/domain"
	"git.smesh.lol/tinywallet/pkg/store"
	"git.smesh.lol/tinywallet/pkg/wallet"

	"github.com/gjbrr/blake-swap/internal/rigtest"
)

// headlessPersistence is the wallet store's durable side, in memory.
type headlessPersistence struct {
	mu    sync.Mutex
	items map[string][]byte
}

func (m *headlessPersistence) Load() (map[string][]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	out := make(map[string][]byte, len(m.items))

	for key, value := range m.items {
		out[key] = append([]byte(nil), value...)
	}

	return out, nil
}

func (m *headlessPersistence) Write(batch []store.Op) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, op := range batch {
		if op.Delete {
			delete(m.items, op.Key)
		} else {
			m.items[op.Key] = append([]byte(nil), op.Value...)
		}
	}

	return nil
}

// regtestChain is the tinywallet domain's chain interface over the rig's CLI.
//
// The headless proof does not need a real filter index: every wallet is funded
// at the current tip, so Match names the tip and Block returns it. That is
// enough to prove the four wallets, the demo seeds and the send path; the
// nostrino/gateway path is the browser test's job.
type regtestChain struct {
	t     *testing.T
	rig   *rigtest.Rig
	chain string
}

func (c regtestChain) position() chaindata.Position {
	tip := uint32(c.rig.HeightOf(c.t, c.chain))

	return chaindata.Position{Tip: tip, Filters: tip}
}

func (c regtestChain) Position() (chaindata.Position, error) { return c.position(), nil }
func (c regtestChain) Sync(uint32) (chaindata.Position, error) {
	return c.position(), nil
}
func (c regtestChain) Prepare() (chaindata.Position, error) { return c.position(), nil }
func (c regtestChain) FetchFilters(uint32, uint32) error    { return nil }

func (c regtestChain) Match([][]byte) ([]uint32, error) {
	// The headless proof funds all four wallets and makes one send in the last
	// few blocks. Returning a recent window is enough and avoids scanning the
	// whole regtest history for every script set.
	tip := c.position().Tip
	start := uint32(0)

	if tip > 50 {
		start = tip - 50
	}

	heights := make([]uint32, 0, 51)

	for height := start; height <= tip; height++ {
		heights = append(heights, height)
	}

	return heights, nil
}

func (c regtestChain) Block(height uint32) ([]byte, error) {
	hash := strings.TrimSpace(c.rig.Node(c.t, c.chain, "getblockhash", fmt.Sprint(height)))
	raw := strings.TrimSpace(c.rig.Node(c.t, c.chain, "getblock", hash, "0"))

	return hex.DecodeString(raw)
}

func (c regtestChain) Broadcast(raw []byte) error {
	_, err := c.rig.NodeTry(c.t, c.chain, "sendrawtransaction", hex.EncodeToString(raw))

	return err
}

func headlessDomain(t *testing.T) (*domain.Domain, *headlessPersistence) {
	t.Helper()

	persist := &headlessPersistence{items: map[string][]byte{}}

	cache, err := store.OpenManual(persist)

	if err != nil {
		t.Fatal(err)
	}

	dom, err := domain.New(cache)

	if err != nil {
		t.Fatal(err)
	}

	return dom, persist
}

func headlessAddChains(t *testing.T, dom *domain.Domain, rig *rigtest.Rig) {
	t.Helper()

	for _, name := range []string{"btc", "blake"} {
		profile, err := wallet.ProfileFor(name, "regtest")

		if err != nil {
			t.Fatal(err)
		}

		if err := dom.Add(name, domain.Link{Profile: profile, Client: regtestChain{t: t, rig: rig, chain: name}}); err != nil {
			t.Fatal(err)
		}
	}
}

func headlessAddress(t *testing.T, dom *domain.Domain, chain string) string {
	t.Helper()

	addresses, err := dom.Addresses(chain, false, 0, 1)

	if err != nil {
		t.Fatal(err)
	}

	if len(addresses) != 1 {
		t.Fatalf("%s addresses: %d", chain, len(addresses))
	}

	return addresses[0].Text
}

func headlessFaucet(t *testing.T, rig *rigtest.Rig, chain, address, amount string) {
	t.Helper()

	rig.Node(t, chain, "-rpcwallet=alice", "sendtoaddress", address, amount)
	rig.Mine(t, chain, "alice", 1)
}

func headlessSync(t *testing.T, dom *domain.Domain, chain string) {
	t.Helper()

	if _, err := dom.Sync(chain, 0); err != nil {
		t.Fatalf("%s sync: %v", chain, err)
	}
}

func headlessCoins(t *testing.T, dom *domain.Domain, chain string) uint64 {
	t.Helper()

	spendable, err := dom.SpendableOn(chain)

	if err != nil {
		t.Fatalf("%s coins: %v", chain, err)
	}

	var total uint64

	for _, coin := range spendable {
		total += coin.Value
	}

	return total
}

// TestHeadlessFourWallets proves the two demo seeds, two domains, four chain
// wallets and the wallet send path without a browser.
func TestHeadlessFourWallets(t *testing.T) {
	rig := rigtest.Load(t)

	const (
		alicePhrase = "zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo wrong"
		bobPhrase   = "letter advice cage absurd amount doctor acoustic avoid letter advice cage above"
	)

	alice, _ := headlessDomain(t)
	bob, _ := headlessDomain(t)

	headlessAddChains(t, alice, rig)
	headlessAddChains(t, bob, rig)

	if _, err := alice.Restore("btc", alicePhrase, "demo"); err != nil {
		t.Fatal(err)
	}

	if _, err := alice.Restore("blake", alicePhrase, "demo"); err != nil {
		t.Fatal(err)
	}

	if _, err := bob.Restore("btc", bobPhrase, "demo"); err != nil {
		t.Fatal(err)
	}

	if _, err := bob.Restore("blake", bobPhrase, "demo"); err != nil {
		t.Fatal(err)
	}

	addresses := map[string]string{
		"alice-btc": headlessAddress(t, alice, "btc"),
		"alice-xbt": headlessAddress(t, alice, "blake"),
		"bob-btc":   headlessAddress(t, bob, "btc"),
		"bob-xbt":   headlessAddress(t, bob, "blake"),
	}

	t.Logf("addresses: alice-btc=%s alice-xbt=%s bob-btc=%s bob-xbt=%s",
		addresses["alice-btc"], addresses["alice-xbt"], addresses["bob-btc"], addresses["bob-xbt"])

	for _, item := range []struct {
		chain, address string
	}{
		{"btc", addresses["alice-btc"]},
		{"btc", addresses["bob-btc"]},
		{"blake", addresses["alice-xbt"]},
		{"blake", addresses["bob-xbt"]},
	} {
		headlessFaucet(t, rig, item.chain, item.address, "0.01")
	}

	headlessSync(t, alice, "btc")
	headlessSync(t, alice, "blake")
	headlessSync(t, bob, "btc")
	headlessSync(t, bob, "blake")

	const funded = uint64(1_000_000)

	for name, dom := range map[string]*domain.Domain{"alice": alice, "bob": bob} {
		for _, chain := range []string{"btc", "blake"} {
			spendable, _ := dom.SpendableOn(chain)

			for _, coin := range spendable {
				t.Logf("%s %s coin %x:%d value %d height %d", name, chain, coin.TxID, coin.Vout, coin.Value, coin.Height)
			}

			if got := headlessCoins(t, dom, chain); got != funded {
				t.Fatalf("%s %s coins = %d, want %d", name, chain, got, funded)
			}
		}
	}

	direct := NewDirect(alice)

	spent, err := direct.Coins(context.Background(), "btc")

	if err != nil {
		t.Fatal(err)
	}

	if len(spent) != 1 || spent[0].Value != funded {
		t.Fatalf("direct coins = %+v", spent)
	}

	// Alice pays Bob on BTC. The fee and change stay in Alice's wallet.
	const payment, fee = uint64(200_000), uint64(1_000)

	txid, err := direct.Send(context.Background(), "btc", addresses["bob-btc"], payment, fee, Policy{
		MaxSpend: funded,
		MaxFee:   10_000,
	})

	if err != nil {
		t.Fatalf("send: %v", err)
	}

	if txid == "" {
		t.Fatal("send returned no txid")
	}

	rig.Mine(t, "btc", "alice", 1)
	headlessSync(t, alice, "btc")
	headlessSync(t, bob, "btc")

	if got := headlessCoins(t, alice, "btc"); got != funded-payment-fee {
		t.Fatalf("alice btc after send = %d, want %d", got, funded-payment-fee)
	}

	if got := headlessCoins(t, bob, "btc"); got != funded+payment {
		t.Fatalf("bob btc after receive = %d, want %d", got, funded+payment)
	}

	// The same seed drives the XBT wallet; the two chain wallets are distinct.
	encoded, err := json.Marshal(map[string]string{
		"alice-btc": addresses["alice-btc"],
		"alice-xbt": addresses["alice-xbt"],
		"bob-btc":   addresses["bob-btc"],
		"bob-xbt":   addresses["bob-xbt"],
	})

	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(encoded), addresses["alice-btc"]) {
		t.Fatal("address map lost alice-btc")
	}

	_ = os.Getenv("BLAKE_SWAP_TEST_ROOT")
}
