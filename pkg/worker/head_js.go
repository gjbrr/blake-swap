//go:build js && wasm

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"git.smesh.lol/nostrino/pkg/chain"
	"git.smesh.lol/nostrino/pkg/idbstore"
	"git.smesh.lol/nostrino/pkg/jsws"
	"git.smesh.lol/nostrino/pkg/neutrino"
	"git.smesh.lol/nostrino/pkg/relay"
	"git.smesh.lol/nostrino/pkg/tunnel"
	twdomain "git.smesh.lol/tinywallet/pkg/domain"
	twstore "git.smesh.lol/tinywallet/pkg/store"
	"git.smesh.lol/tinywallet/pkg/wallet"

	"github.com/gjbrr/blake-swap/pkg/amount"
	"github.com/gjbrr/blake-swap/pkg/coord"
	"github.com/gjbrr/blake-swap/pkg/fund"
	"github.com/gjbrr/blake-swap/pkg/localwallet"
	"github.com/gjbrr/blake-swap/pkg/model"
	"github.com/gjbrr/blake-swap/pkg/nostr"
	"github.com/gjbrr/blake-swap/pkg/proto"
	enginestore "github.com/gjbrr/blake-swap/pkg/store"
	"github.com/gjbrr/blake-swap/pkg/swap"
)

// headRescanFloors is where a wallet with no state of its own must begin.
//
// A restored vault arrives with swap records and no wallet history: the seed was
// in the backup, the coins it derived were not. The record's scan start is the
// height the swap was created at, which is at or below its funding, so a scan
// from there finds the HTLC the record names. Nothing to restore means the
// wallet is new and the tip is the honest birthday.
func headRescanFloors(ctx context.Context, records interface {
	List(context.Context) ([]string, error)
	Load(context.Context, string) (*model.Swap, error)
}) (map[string]uint32, error) {
	ids, err := records.List(ctx)

	if err != nil {
		return nil, fmt.Errorf("head rescan floor: %w", err)
	}

	floors := map[string]uint32{}

	for _, id := range ids {
		swap, err := records.Load(ctx, id)

		if err != nil {
			// A record that cannot be read is not a reason to refuse a head: the
			// rest of the history is still where it is, and the operator sees the
			// failure when they open that swap.
			continue
		}

		for name, start := range map[string]*int64{
			"btc": swap.BTCScanStartHeight, "blake": swap.BlakeScanStartHeight,
		} {
			if start == nil || *start <= 0 {
				continue
			}

			height := uint32(*start)

			// The filter for the start height itself can contain the funding
			// transaction, so start one block below it.
			if height > 0 {
				height--
			}

			if current, ok := floors[name]; !ok || height < current {
				floors[name] = height
			}
		}
	}

	return floors, nil
}

// headPassphrase seals the head's two wallets in its own store.
//
// It is not the vault's passphrase and not a secret the person is asked for: the
// seed that matters is already sealed in the vault, and this only keeps the
// derived wallet documents from being readable as plaintext in a profile dump.
const headPassphrase = "demo"

// walletSnapshot reads the head wallet's own documents for the vault backup.
//
// The documents are the coin table, the scan position and the watch set: the
// seed can rebuild the keys, but nothing but a rescan can rebuild the coins, and
// a restored head that already knows its coins is usable at once. They are sealed
// with the vault by the caller, so this returns plaintext documents and never
// writes them anywhere itself.
func (d *engineDomain) walletSnapshot(ctx context.Context) ([]byte, error) {
	d.headMu.Lock()
	plan := d.head
	d.headMu.Unlock()

	if plan == nil {
		return nil, nil
	}

	db, err := twstore.OpenIndexedDB("tinywallet-head-" + headSeedTag(plan))

	if err != nil {
		return nil, fmt.Errorf("head wallet snapshot: %w", err)
	}

	documents, err := db.Load()

	if err != nil {
		return nil, fmt.Errorf("head wallet snapshot: %w", err)
	}

	if len(documents) == 0 {
		return nil, nil
	}

	encoded, err := json.Marshal(documents)

	if err != nil {
		return nil, fmt.Errorf("head wallet snapshot: %w", err)
	}

	return encoded, nil
}

// restoreWalletSnapshot writes a backed-up wallet into an empty wallet store.
//
// It is called with headMu held, from buildHead. The empty check is the whole
// safety property: a wallet that this browser already built is newer than any
// snapshot, and replacing it would lose every coin the snapshot did not know.
func (d *engineDomain) restoreWalletSnapshot(ctx context.Context, plan *headPlan) error {
	raw, err := d.vault.readSecret(ctx, SecretWalletSnapshot)

	if err != nil {
		return fmt.Errorf("head wallet snapshot: %w", err)
	}

	if raw == "" {
		return nil
	}

	documents := map[string][]byte{}

	if err := json.Unmarshal([]byte(raw), &documents); err != nil {
		return fmt.Errorf("head wallet snapshot: %w", err)
	}

	if len(documents) == 0 {
		return nil
	}

	db, err := twstore.OpenIndexedDB("tinywallet-head-" + headSeedTag(plan))

	if err != nil {
		return fmt.Errorf("head wallet snapshot: %w", err)
	}

	existing, err := db.Load()

	if err != nil {
		return fmt.Errorf("head wallet snapshot: %w", err)
	}

	if len(existing) > 0 {
		// The wallet is already here. A snapshot is a copy that may be older, so
		// the one on disk wins.
		return nil
	}

	batch := make([]twstore.Op, 0, len(documents))

	for key, value := range documents {
		batch = append(batch, twstore.Op{Key: key, Value: value})
	}

	if err := db.Write(batch); err != nil {
		return fmt.Errorf("head wallet snapshot: %w", err)
	}

	println("head: restored " + itoa(uint32(len(documents))) + " wallet documents from the vault")

	return nil
}

// buildHead assembles the browser head: two tinywallet seeds over two
// nostrino clients, each behind the domain.Chain adapter, and the same swap
// engine the headless T1.5 test drives.
//
// This is the arrangement the two-pane simulation needs: no JSON-RPC, no node
// wallet names. Each origin has its own seed and its own nostrino store, so the
// two heads are independent.
func (d *engineDomain) buildHead(ctx context.Context) (*swap.Engine, error) {
	d.headMu.Lock()
	defer d.headMu.Unlock()

	plan := d.head

	if plan == nil {
		return nil, fmt.Errorf("no head configured")
	}

	println("head: building " + plan.Network)

	if d.vault == nil || d.vault.store == nil {
		return nil, fmt.Errorf("the vault is locked")
	}

	// A rebuilt head must not leave the previous wallet cache, chain clients or
	// chain stores pointing at the databases behind it.
	d.closeHeadLocked()

	println("head: previous build closed")

	// A restored vault arrives with the head wallet's documents inside it. They
	// are written back before the cache opens, and only when this browser has no
	// wallet state yet: a wallet that is already here is newer than the backup by
	// definition, and overwriting it would lose coins the backup predates.
	if err := d.restoreWalletSnapshot(ctx, plan); err != nil {
		return nil, err
	}

	cache, err := openHeadWalletStore(plan)

	if err != nil {
		return nil, err
	}

	println("head: wallet store open")

	d.headCloser = cache

	dom, err := twdomain.New(cache)

	if err != nil {
		return nil, fmt.Errorf("head domain: %w", err)
	}

	println("head: wallet domain built")

	// A restored vault has swap records but this browser has no wallet state yet.
	// Its first scan must start where the swaps started, not at today's tip.
	floors, err := headRescanFloors(ctx, d.vault.store)

	if err != nil {
		return nil, err
	}

	nodes := map[string]swap.Node{}

	for _, name := range []string{"btc", "blake"} {
		phrase := plan.Phrases[name]
		peer := plan.Peers[name]

		if phrase == "" || peer == "" {
			return nil, fmt.Errorf("head %s: seed phrase and peer are both required", name)
		}

		profile, err := wallet.ProfileFor(name, plan.Network)

		if err != nil {
			return nil, fmt.Errorf("head %s: %w", name, err)
		}

		source, err := chain.ByName(chainProfileName(name, plan.Network))

		if err != nil {
			return nil, fmt.Errorf("head %s profile: %w", name, err)
		}

		println("head " + name + ": opening the chain store")

		chainStore, err := idbstore.Open(ctx, idbstore.Config{Chain: name})

		if err != nil {
			return nil, fmt.Errorf("head %s store: %w", name, err)
		}

		println("head " + name + ": chain store open")

		if d.headStores == nil {
			d.headStores = map[string]any{}
		}

		d.headStores[name] = chainStore
		d.headShutdown = append(d.headShutdown, func() {
			_ = chainStore.Close(context.Background())
		})

		// An installed app keeps its chains in OPFS as a recovery copy. An
		// empty store is seeded from it before the client connects, so a lost
		// IndexedDB costs the blocks since the last mirror, not the chain.
		if err := restoreChainMirror(ctx, name, chainStore); err != nil {
			return nil, err
		}

		client, err := neutrino.New(neutrino.Config{
			Profile: source, Store: chainStore,
			Dial: func(ctx context.Context) (net.Conn, error) {
				return dialPeer(ctx, peer, name)
			},
		})

		if err != nil {
			return nil, fmt.Errorf("head %s client: %w", name, err)
		}

		println("head " + name + ": dialing " + peer)

		if err := client.Connect(ctx); err != nil {
			return nil, fmt.Errorf("head %s connect: %w", name, err)
		}

		println("head " + name + ": connected")

		// The client is closed before its store: the shutdown list runs in
		// reverse, so this entry is executed first.
		d.headShutdown = append(d.headShutdown, func() {
			_ = client.Close()
		})

		adapter, err := localwallet.NewNostrinoChain(client)

		if err != nil {
			return nil, fmt.Errorf("head %s adapter: %w", name, err)
		}

		if err := dom.Add(name, twdomain.Link{Profile: profile, Client: adapter}); err != nil {
			return nil, fmt.Errorf("head %s add: %w", name, err)
		}

		// The wallet's own state is durable, so a reload finds the wallet it
		// made before: same seed, same coins, same scan position. Only a first
		// build derives it and gives it a birthday at the tip.
		born := false

		if _, err := dom.Restore(name, phrase, headPassphrase); err != nil {
			if !errors.Is(err, twdomain.ErrHasWallet) {
				return nil, fmt.Errorf("head %s restore: %w", name, err)
			}

			if err := dom.Unlock(name, headPassphrase); err != nil {
				return nil, fmt.Errorf("head %s unlock: %w", name, err)
			}

			println("head " + name + ": wallet found in the durable store")
		} else {
			born = true
		}

		println("head " + name + ": preparing headers")

		position, err := adapter.Prepare()

		if err != nil {
			return nil, fmt.Errorf("head %s prepare: %w", name, err)
		}

		println(fmt.Sprintf("head %s: prepared at %d", name, position.Tip))

		if born {
			// A first build has no history of its own, so it starts the filter
			// scan at the tip rather than at the chain's genesis. The exception is
			// a restored vault: its records name where their swaps began, and a
			// scan from today's tip would never see the funding those records
			// describe.
			birthday := position.Tip

			if floor, ok := floors[name]; ok && floor < birthday {
				birthday = floor

				println(fmt.Sprintf("head %s: rescanning from %d for the restored records", name, floor))
			}

			if err := dom.SetFilterFrom(name, birthday); err != nil {
				return nil, fmt.Errorf("head %s birthday: %w", name, err)
			}
		}

		println("head " + name + ": syncing filters")

		if _, err := dom.Sync(name, 0); err != nil {
			return nil, fmt.Errorf("head %s sync: %w", name, err)
		}

		println("head " + name + ": ready")

		// The first build has just verified a chain; an installed app's mirror
		// should hold it from that moment, not from the first background pass
		// five minutes later.
		go d.saveChainMirror(name, plan.Network, chainStore, true)

		light := &localwallet.LightChain{
			ChainName: name, HRP: plan.HRP,
			Client: adapter, Wallet: dom, WalletName: name,
		}

		nodes[name] = localwallet.New(light, localwallet.NewDirect(dom))
	}

	identity, err := d.identity(ctx)

	if err != nil {
		return nil, err
	}

	relays, err := readRelayList(ctx, d.vault)

	if err != nil {
		return nil, err
	}

	mode, err := d.mode(ctx)

	if err != nil {
		return nil, err
	}

	// The swap records are the vault's encrypted store, not a side database:
	// they carry the secret, so they must be sealed with the vault passphrase and
	// they must be inside the thing a backup exports. Losing them on a reload
	// would lose the swap, which is exactly what the vault exists to prevent.
	//
	// The funding intents are the crash marker written before a broadcast. They
	// are separate because they are not protocol records and a lost one costs a
	// re-observation, not a swap.
	intents, err := openIndexedKV("blake-swap-funding")

	if err != nil {
		return nil, err
	}

	funding, err := fund.OpenDurableStore(intents)

	if err != nil {
		return nil, err
	}

	engine := swap.NewEngine(
		d.vault.store,
		funding,
		nodes["blake"],
		nodes["btc"],
	)

	engine.Identity = identity
	engine.Mode = mode
	engine.Role = enginestore.Alice
	engine.BlakeWallet = "blake"
	engine.BTCWallet = "btc"
	// The head has no separate watch-only wallet: the domain's own wallet holds
	// the watch set, and WatchHTLC imports the counterparty contract into it.
	engine.BlakeWatchWallet = "blake"
	engine.BTCWatchWallet = "btc"
	engine.Transport = &coord.NostrTransport{
		Client:   &nostr.Client{Dialer: d.dialer, Relays: relays, Cache: nostr.NewMemoryCache()},
		Identity: identity,
	}

	d.headEngine = engine
	d.headDomain = dom

	// The gateway is a chain-data service, not a one-shot read: keep following
	// both chains after the build so a funding or a settlement the other head
	// broadcasts becomes visible without the operator pressing anything.
	if !d.headLoop {
		d.headLoop = true

		go d.headService()
	}

	return engine, nil
}

// headService follows both chains for the life of the worker.
//
// It is the "nostrino keeps operating" half of the head: the tunnel stays
// alive, the filter and header stores advance, and the next wallets.status or
// reconcile sees the other head's blocks. It skips a chain another command is
// syncing rather than failing; the domain allows one sync per chain.
func (d *engineDomain) headService() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for range ticker.C {
		d.syncHeadServiceOnce()
	}
}

// syncHeadServiceOnce is one background pass over both chains.
//
// It holds headMu for the whole pass, so a vault import or a new plan waits for
// it instead of closing the wallet store it is writing to.
func (d *engineDomain) syncHeadServiceOnce() {
	d.headMu.Lock()
	defer d.headMu.Unlock()

	dom := d.headDomain

	if dom == nil {
		return
	}

	for _, name := range []string{"btc", "blake"} {
		report, err := dom.Sync(name, 0)

		if err != nil {
			if errors.Is(err, twdomain.ErrSyncInProgress) {
				continue
			}

			println("head service " + name + ": " + err.Error())

			continue
		}

		if len(report.New) > 0 {
			logHeadSync(name, report)

			store, _ := d.headStores[name].(*idbstore.Store)
			network := ""
			if d.head != nil {
				network = d.head.Network
			}

			go d.saveChainMirror(name, network, store, false)
		}
	}
}

// headSync advances both chains and reports the wallets.
//
// The head engine is built once, so its wallet view is a snapshot. This is the
// refresh: it walks each chain to its tip, scans the new filters and blocks,
// then answers with what the two wallets hold now.
func (d *engineDomain) headSync(ctx context.Context, request proto.Request) proto.Result {
	if _, err := d.build(ctx); err != nil {
		return failed(request.Command, err)
	}

	for _, name := range []string{"btc", "blake"} {
		var report twdomain.Report

		// The background service may already hold the one sync slot for this
		// chain. An explicit refresh waits for it instead of reporting a failure
		// the operator cannot act on. One transport failure is retried: a relay
		// tunnel can time out a single request and answer the next one, and a
		// sync is read-only, so repeating it is safe.
		waited := 0
		retried := false

		for {
			var err error

			report, err = d.headDomain.Sync(name, 0)

			if err == nil {
				break
			}

			if errors.Is(err, twdomain.ErrSyncInProgress) {
				waited++

				if waited > 120 {
					return failed(request.Command, fmt.Errorf("head %s sync: %w", name, err))
				}

				time.Sleep(time.Second)

				continue
			}

			if !retried {
				retried = true

				time.Sleep(2 * time.Second)

				continue
			}

			return failed(request.Command, fmt.Errorf("head %s sync: %w", name, err))
		}

		logHeadSync(name, report)

		d.headMu.Lock()
		store, _ := d.headStores[name].(*idbstore.Store)
		network := ""
		if d.head != nil {
			network = d.head.Network
		}
		d.headMu.Unlock()

		// The explicit refresh is also the moment the installed app's mirror is
		// brought up to date; a person who pressed Refresh should not lose the
		// blocks they just synced. The write runs beside the sync: a slow disk
		// must not hold the wallet status behind it.
		go d.saveChainMirror(name, network, store, true)
	}

	return d.headWalletStatus(ctx, request)
}

// logHeadSync writes one sync line to the browser console.
func logHeadSync(name string, report twdomain.Report) {
	println(fmt.Sprintf("head %s sync: from=%d tip=%d filters=%d matched=%v new=%v",
		name, report.From, report.Position.Tip, report.Position.Filters,
		report.Matched, report.New))
}

// headWalletStatus reports the two wallets this head holds.
//
// The RPC path asks a node which named wallets it has. A head has no node
// wallet names at all: its two wallets are the domain's, so the status is the
// domain's own spendable total and receive address per chain.
func (d *engineDomain) headWalletStatus(ctx context.Context, request proto.Request) proto.Result {
	if _, err := d.build(ctx); err != nil {
		return failed(request.Command, err)
	}

	dom := d.headDomain
	slots := make([]proto.WalletSlotView, 0, 2)
	lines := make([]string, 0, 2)

	for _, item := range []struct {
		name  string
		label string
	}{
		{name: "btc", label: "BTC"},
		{name: "blake", label: "BLAKE"},
	} {
		spendable, err := dom.SpendableOn(item.name)

		if err != nil {
			return failed(request.Command, err)
		}

		var total uint64

		for _, coin := range spendable {
			total += coin.Value
		}

		address := ""

		if addresses, err := dom.Addresses(item.name, false, 0, 1); err == nil && len(addresses) > 0 {
			address = addresses[0].Text
		}

		slots = append(slots, proto.WalletSlotView{
			Slot: item.name, Label: item.label, Chain: item.name,
			Name: item.name, State: "loaded", Loaded: true,
			Balance: amount.Sats(total).String(), Address: address,
		})

		lines = append(lines, item.label+": "+amount.Sats(total).String()+" to "+address)
	}

	views := proto.WalletView{
		Blake: "blake", BTC: "btc",
		Visible: map[string]bool{"blake": true, "btc": true},
		Slots:   slots,
	}

	return withView(proto.Result{
		Command: request.Command, OK: true, Text: strings.Join(lines, "\n"),
	}, views)
}

// headStatus reports both chain tips the head's gateways serve.
//
// It is engine.status for a head: the same two heights, read through the
// gateways instead of a node's JSON-RPC. A head that cannot reach a chain says
// so per chain rather than failing the whole command, because one gateway being
// down is not the other chain being down.
func (d *engineDomain) headStatus(ctx context.Context, request proto.Request) proto.Result {
	if _, err := d.build(ctx); err != nil {
		return failed(request.Command, err)
	}

	dom := d.headDomain
	heights := proto.HeightView{}
	lines := make([]string, 0, 2)

	for _, item := range []struct {
		name   string
		label  string
		target *int64
	}{
		{name: "btc", label: "Bitcoin", target: &heights.BTC},
		{name: "blake", label: "BLAKE", target: &heights.Blake},
	} {
		status, err := dom.Status(item.name)

		if err != nil {
			lines = append(lines, item.label+" height: unavailable ("+err.Error()+")")

			continue
		}

		tip := int64(status.Position.Tip)
		*item.target = tip
		lines = append(lines, item.label+" height: "+strconv.FormatInt(tip, 10))
	}

	return withView(proto.Result{
		Command: request.Command, OK: true, Text: strings.Join(lines, "\n"),
	}, proto.SetupView{Heights: heights, ProxyHealthy: true})
}

// chainProfileName is the nostrino profile a head follows. The profile carries
// the network parameters (genesis, magic, checkpoints), not the application's
// name for the chain, so a regtest head follows the regtest profile whichever
// side it is on. Mainnet is the one case where the two sides differ.
func chainProfileName(app, network string) string {
	if network == "" || network == "mainnet" {
		if app == "blake" {
			return "xbt"
		}

		return "btc"
	}

	return network
}

// dialPeer opens the chain-data connection a head follows. A gateway URI is
// dialed over the relay tunnel, which is what the browser deployment uses; a
// raw ws:// or wss:// address is dialed as a direct WebSocket peer.
func dialPeer(ctx context.Context, peer, app string) (net.Conn, error) {
	switch {
	case strings.HasPrefix(peer, tunnel.Scheme+"://"):
		return tunnel.DialURI(ctx, peer, tunnel.DialConfig{
			Chain: app,
			// Inside the browser the relay WebSocket is the browser's own:
			// a Go net dialer in wasm has no netdev and cannot resolve a host.
			TransportFactory: func(url string) (relay.Transport, error) {
				return jsws.Dial(url)
			},
		})
	case strings.HasPrefix(peer, "ws://"), strings.HasPrefix(peer, "wss://"):
		return jsws.DialStream(peer)
	default:
		return nil, fmt.Errorf("head %s: peer %q is neither %s:// nor ws://", app, peer, tunnel.Scheme)
	}
}
