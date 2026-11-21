//go:build js && wasm

package worker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"git.smesh.lol/nostrino/pkg/chain"
	"git.smesh.lol/nostrino/pkg/idbstore"
	"git.smesh.lol/nostrino/pkg/jsws"
	"git.smesh.lol/nostrino/pkg/neutrino"
	"git.smesh.lol/nostrino/pkg/relay"
	"git.smesh.lol/nostrino/pkg/tunnel"
	"git.smesh.lol/tinywallet/pkg/domain"
	"git.smesh.lol/tinywallet/pkg/store"
	"git.smesh.lol/tinywallet/pkg/wallet"

	"github.com/gjbrr/blake-swap/pkg/amount"
	"github.com/gjbrr/blake-swap/pkg/coord"
	"github.com/gjbrr/blake-swap/pkg/fund"
	"github.com/gjbrr/blake-swap/pkg/localwallet"
	"github.com/gjbrr/blake-swap/pkg/nostr"
	"github.com/gjbrr/blake-swap/pkg/proto"
	enginestore "github.com/gjbrr/blake-swap/pkg/store"
	"github.com/gjbrr/blake-swap/pkg/swap"
)

// buildHead assembles the browser head: two tinywallet seeds over two
// nostrino clients, each behind the domain.Chain adapter, and the same swap
// engine the headless T1.5 test drives.
//
// This is the arrangement the two-pane simulation needs: no JSON-RPC, no node
// wallet names. Each origin has its own seed and its own nostrino store, so the
// two heads are independent.
func (d *engineDomain) buildHead(ctx context.Context) (*swap.Engine, error) {
	plan := d.head

	if plan == nil {
		return nil, fmt.Errorf("no head configured")
	}

	cache, err := store.OpenManual(newHeadPersistence())

	if err != nil {
		return nil, fmt.Errorf("head store: %w", err)
	}

	dom, err := domain.New(cache)

	if err != nil {
		return nil, fmt.Errorf("head domain: %w", err)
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

		adapter, err := localwallet.NewNostrinoChain(client)

		if err != nil {
			return nil, fmt.Errorf("head %s adapter: %w", name, err)
		}

		if err := dom.Add(name, domain.Link{Profile: profile, Client: adapter}); err != nil {
			return nil, fmt.Errorf("head %s add: %w", name, err)
		}

		if _, err := dom.Restore(name, phrase, "demo"); err != nil {
			return nil, fmt.Errorf("head %s restore: %w", name, err)
		}

		// The head's wallet store starts empty on every build, so the wallet is
		// born at the tip: verify the headers and filter headers first, then
		// start the filter scan there rather than at the chain's genesis.
		println("head " + name + ": preparing headers")

		position, err := adapter.Prepare()

		if err != nil {
			return nil, fmt.Errorf("head %s prepare: %w", name, err)
		}

		println(fmt.Sprintf("head %s: prepared at %d", name, position.Tip))

		if err := dom.SetFilterFrom(name, position.Tip); err != nil {
			return nil, fmt.Errorf("head %s birthday: %w", name, err)
		}

		println("head " + name + ": syncing filters")

		if _, err := dom.Sync(name, 0); err != nil {
			return nil, fmt.Errorf("head %s sync: %w", name, err)
		}

		println("head " + name + ": ready")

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

	engine := swap.NewEngine(
		enginestore.NewMemory(),
		fund.NewMemStore(),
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
		dom := d.headDomain

		if dom == nil {
			continue
		}

		for _, name := range []string{"btc", "blake"} {
			report, err := dom.Sync(name, 0)

			if err != nil {
				if errors.Is(err, domain.ErrSyncInProgress) {
					continue
				}

				println("head service " + name + ": " + err.Error())

				continue
			}

			if len(report.New) > 0 {
				logHeadSync(name, report)
			}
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
		var report domain.Report

		// The background service may already hold the one sync slot for this
		// chain. An explicit refresh waits for it instead of reporting a
		// failure the operator cannot act on.
		for attempt := 0; ; attempt++ {
			var err error

			report, err = d.headDomain.Sync(name, 0)

			if err == nil {
				break
			}

			if errors.Is(err, domain.ErrSyncInProgress) && attempt < 60 {
				time.Sleep(time.Second)

				continue
			}

			return failed(request.Command, fmt.Errorf("head %s sync: %w", name, err))
		}

		logHeadSync(name, report)
	}

	return d.headWalletStatus(ctx, request)
}

// logHeadSync writes one sync line to the browser console.
func logHeadSync(name string, report domain.Report) {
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
