//go:build js && wasm

package worker

import (
	"context"
	"fmt"
	"net"
	"strings"

	"git.smesh.lol/nostrino/pkg/chain"
	"git.smesh.lol/nostrino/pkg/idbstore"
	"git.smesh.lol/nostrino/pkg/jsws"
	"git.smesh.lol/nostrino/pkg/neutrino"
	"git.smesh.lol/nostrino/pkg/tunnel"
	"git.smesh.lol/tinywallet/pkg/domain"
	"git.smesh.lol/tinywallet/pkg/store"
	"git.smesh.lol/tinywallet/pkg/wallet"

	"github.com/gjbrr/blake-swap/pkg/coord"
	"github.com/gjbrr/blake-swap/pkg/fund"
	"github.com/gjbrr/blake-swap/pkg/localwallet"
	"github.com/gjbrr/blake-swap/pkg/nostr"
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

		chainStore, err := idbstore.Open(ctx, idbstore.Config{Chain: name})

		if err != nil {
			return nil, fmt.Errorf("head %s store: %w", name, err)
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

		if err := client.Connect(ctx); err != nil {
			return nil, fmt.Errorf("head %s connect: %w", name, err)
		}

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

		if _, err := dom.Sync(name, 0); err != nil {
			return nil, fmt.Errorf("head %s sync: %w", name, err)
		}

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
	engine.BlakeWatchWallet = ""
	engine.BTCWatchWallet = ""
	engine.Transport = &coord.NostrTransport{
		Client:   &nostr.Client{Dialer: d.dialer, Relays: relays, Cache: nostr.NewMemoryCache()},
		Identity: identity,
	}

	return engine, nil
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
		return tunnel.DialURI(ctx, peer, tunnel.DialConfig{Chain: app})
	case strings.HasPrefix(peer, "ws://"), strings.HasPrefix(peer, "wss://"):
		return jsws.DialStream(peer)
	default:
		return nil, fmt.Errorf("head %s: peer %q is neither %s:// nor ws://", app, peer, tunnel.Scheme)
	}
}
