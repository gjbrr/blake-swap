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
	"sync/atomic"
	"time"

	"git.smesh.lol/nostrino/pkg/chain"
	"git.smesh.lol/nostrino/pkg/crypto/chainhash"
	"git.smesh.lol/nostrino/pkg/filtercache"
	"git.smesh.lol/nostrino/pkg/headercache"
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
	"github.com/gjbrr/blake-swap/pkg/platform"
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

		//
		// The chain this head is dialing is enforced here, at the one place a peer
		// becomes a connection, rather than trusted from wherever the URI came from.
		// A sealed plan can predate this rule, and a gateway's own listing names every
		// chain it serves; either way the tunnel must be told one chain, or the peer
		// answers with headers that do not continue it and neutrino refuses with "peer
		// chain does not connect to the stored chain".
		//
		peer := peerForChain(plan.Peers[name], name)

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

		chainStore, err := openChainStoreFor(ctx, name, source)

		if err != nil {
			return nil, fmt.Errorf("head %s store: %w", name, err)
		}

		println("head " + name + ": chain store open")

		//
		// The relay caches compact filters for the chains it carries, and a cached
		// filter is one the gateway does not have to serve. Turning the cache on is
		// not a trust decision: neutrino checks every filter against the filter hash
		// this client's own header chain commits to, so a cache that is wrong is a
		// cache that costs a fallback fetch. A head with no relay simply has no cache.
		//
		//
		// The cache tag is the profile's own name, not the name the application calls
		// the chain. A sidecar writes profile.Name, and the application's name is not
		// always the profile's: "blake" is "xbt", and a testnet head asks for
		// "testnet" while the profile is "testnet3". Resolving the alias here means
		// one spelling reaches the cache, whichever one the plan was sealed with.
		//
		filterSource, closeFilters := openFilterCache(plan.Relay, source.Name)

		if closeFilters != nil {
			d.headShutdown = append(d.headShutdown, closeFilters)
		}

		headerSource, closeHeaders := openHeaderCache(plan.Relay, source.Name)

		if closeHeaders != nil {
			d.headShutdown = append(d.headShutdown, closeHeaders)
		}

		blockSource := openBlockService(plan.Blocks[name], source.Name)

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

		//
		// Try the gateways in rank order. Unreachable is not the only way one fails: a
		// gateway can answer the tunnel perfectly and sit in front of a node that serves
		// no compact filters, which is not a transient fault and not something a listing
		// reports. RequireCompactFilters makes the handshake refuse that case in
		// milliseconds instead of leaving the client to wait out a read timeout on a
		// filter request that will never be answered, so a bad candidate costs one
		// round trip and the next one is tried.
		//
		var client *neutrino.Client

		candidates := append([]string{peer}, plan.Fallbacks[name]...)

		//
		// The list can be short for one reason that is nobody's fault: a plan sealed
		// before fallbacks existed carries one gateway and nothing else. When the list runs
		// out the relay is asked again, once, because "this gateway serves no filters" is
		// exactly the case discovery is there to route around and a single stale sealed
		// peer makes the head permanently unusable.
		//
		asked := false

		tried := map[string]bool{}

		for index := 0; index < len(candidates); index++ {
			candidate := candidates[index]
			uri := peerForChain(candidate, name)

			if tried[uri] {
				continue
			}

			tried[uri] = true

			attempt, err := neutrino.New(neutrino.Config{
				Profile: source, Store: chainStore,
				RequireCompactFilters: true,
				Dial: func(ctx context.Context) (net.Conn, error) {
					return dialPeer(ctx, uri, name)
				},
				Progress: func(phase string, tip, filters uint32) {
					d.reportThrottled(name, phase+" "+name+" at "+
						itoa(tip)+" ("+itoa(filters)+" filters)")
				},
				FilterSource: filterSource,
				HeaderSource: headerSource,
				BlockSource:  blockSource,
			})

			if err != nil {
				return nil, fmt.Errorf("head %s client: %w", name, err)
			}

			println("head " + name + ": dialing " + uri)

			if err := attempt.Connect(ctx); err != nil {
				_ = attempt.Close()

				last := fmt.Errorf("head %s connect: %w", name, err)

				println("head " + name + ": gateway unusable (" + err.Error() + ")")

				if index < len(candidates)-1 {
					d.reportProgress("gateway for " + name + " is not usable; trying the next one")

					continue
				}

				if asked || strings.TrimSpace(plan.Relay) == "" {
					return nil, last
				}

				// The sealed list is exhausted. Ask the relay which gateways serve this
				// chain now, and try any that were not in it.
				asked = true

				fresh, err := discoverGateways(ctx, d.gatewayLookup(), plan.Relay, name)

				if err != nil || len(fresh) == 0 {
					return nil, last
				}

				println("head " + name + ": the sealed list is exhausted; asking the relay again")

				d.reportProgress("gateways for " + name + " have changed; asking the relay again")

				for _, info := range fresh {
					extra, err := choosePeer(info, plan.Relay, name)

					if err != nil {
						continue
					}

					candidates = append(candidates, extra)
				}

				continue
			}

			client = attempt
			peer = uri

			break
		}

		if client == nil {
			return nil, fmt.Errorf("head %s: no gateway could be used", name)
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

		//
		// Report what the store already holds before asking the peer for anything. A
		// "peer chain does not connect to the stored chain" is only diagnosable from
		// these three numbers: an anchor from another network and a tip from this one
		// look identical to the error but need opposite fixes.
		//
		reportChainStore(name, chainStore)
		d.reportProgress("verifying " + name + " headers from the checkpoint (this is the slow first sync)")

		println("head " + name + ": preparing headers (first verification of a mainnet chain " +
			"downloads headers from the checkpoint, which takes minutes)")

		started := time.Now()

		position, err := adapter.Prepare()

		if err != nil {
			return nil, fmt.Errorf("head %s prepare: %w", name, err)
		}

		println(fmt.Sprintf("head %s: prepared at %d in %s", name, position.Tip,
			time.Since(started).Round(time.Second)))

		//
		// A gateway can answer the handshake, advertise a height, and then serve nothing
		// above this store's anchor. That is a broken back end, not a slow sync, and
		// waiting does not fix it. The next candidate becomes this chain's primary so the
		// following attempt uses it, and the error says so, because the attempt itself
		// cannot be retried from inside a loop that has already closed the client.
		//
		if claimed := client.PeerTip(); peerHeightIsStale(position.Tip, claimed) {
			rotated := ""

			//
			// A plan sealed before fallbacks existed has none, so rotation has to ask the
			// relay itself. Otherwise the one gateway that cannot serve this chain is also
			// the only one that will ever be tried, and the head stays broken until an
			// operator edits a field.
			//
			if len(plan.Fallbacks[name]) == 0 && strings.TrimSpace(plan.Relay) != "" {
				if fresh, err := discoverGateways(ctx, d.gatewayLookup(), plan.Relay, name); err == nil {
					for _, info := range fresh {
						uri, err := choosePeer(info, plan.Relay, name)

						if err != nil || uri == plan.Peers[name] {
							continue
						}

						plan.Fallbacks[name] = append(plan.Fallbacks[name], uri)
					}
				}
			}

			if len(plan.Fallbacks[name]) > 0 {
				next := plan.Fallbacks[name][0]
				plan.Fallbacks[name] = plan.Fallbacks[name][1:]
				plan.Peers[name] = next
				rotated = "; switched this chain to the next gateway"

				println("head " + name + ": rotating to " + next)

				if secret, ok := peerSecretName(name); ok {
					_ = d.vault.writeSecret(ctx, secret, next)
				}
			}

			return nil, fmt.Errorf(
				"head %s: the gateway advertises height %d but served %d%s",
				name, claimed, position.Tip, rotated)
		}

		//
		// A wallet that has never seen a coin needs no history before today: scanning from an
		// old position costs one getcfilters round trip per block, and twenty thousand of
		// those is minutes of work for blocks that cannot contain anything this wallet owns.
		// A wallet that has seen one keeps its position, because its records name where its
		// swaps began and a scan from today's tip would never see that funding.
		//
		empty := false

		if !born {
			if status, err := dom.Status(name); err == nil {
				empty = status.Matches == 0
			}
		}

		if born || empty {
			if empty {
				println("head " + name + ": no coins found yet, so the scan starts at the tip")
			}

			birthday := scanStart(position.Tip, position.Filters)

			if floor, ok := floors[name]; ok && floor < birthday {
				birthday = floor

				println(fmt.Sprintf("head %s: rescanning from %d for the restored records", name, floor))
			}

			if err := dom.SetFilterFrom(name, birthday); err != nil {
				return nil, fmt.Errorf("head %s birthday: %w", name, err)
			}
		}

		println("head " + name + ": syncing filters")
		d.reportProgress("scanning " + name + " filters from " +
			itoa(uint32(position.Tip)) + " (blocks that mention this wallet)")

		//
		// The filter scan is the longest silent phase: it fetches and matches filters with
		// no per-block callback, so a slow gateway is indistinguishable from a hang. A
		// heartbeat makes the difference visible in the status bar, and it stops as soon as
		// the scan returns rather than outliving it.
		//
		stopBeat := d.scanHeartbeat(dom, name, position.Tip)

		syncErr := syncWithTimeout(dom, name, filterScanTimeout)

		stopBeat()

		if syncErr != nil {
			return nil, fmt.Errorf("head %s sync: %w (headers to %d, filters to %d)",
				name, syncErr, position.Tip, position.Filters)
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
		Client: &nostr.Client{
			Timeout: relayTimeout, DialTimeout: relayDialTimeout,
			Dialer: d.dialer, Relays: relays, Cache: nostr.NewMemoryCache(), AuthKey: identity,
		},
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

// syncHeadChains advances both head chains to their tips.
//
// It is what the market domain calls before it builds a swap: a swap's locktimes are
// absolute heights derived from this wallet's position, and a peer nets them against its
// own height, so a head that is one block behind offers a window that is a block short and
// the peer refuses it. A chain another command is syncing is left to that command; its
// position is fresh anyway.
func (d *engineDomain) syncHeadChains(ctx context.Context) {
	if _, err := d.build(ctx); err != nil {
		return
	}

	d.headMu.Lock()
	dom := d.headDomain
	d.headMu.Unlock()

	if dom == nil {
		return
	}

	for _, name := range []string{"btc", "blake"} {
		if _, err := dom.Sync(name, 0); err != nil && !errors.Is(err, twdomain.ErrSyncInProgress) {
			println("head catch-up " + name + ": " + err.Error())
		}
	}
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
	if atomic.LoadInt32(&d.commanding) > 0 {
		return
	}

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
		Head:    true,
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

// openBlockService points one chain's block source at the sidecar's block service.
//
// A block is the one thing a relay cannot carry, so the gateway that serves the chain
// announces where the service beside it listens. A 404 is a miss: the block is not in that
// cache, and neutrino asks the tunnel exactly as it would without a service.
func openBlockService(baseURL, chainName string) neutrino.BlockSource {
	baseURL = strings.TrimSpace(baseURL)

	if baseURL == "" || strings.TrimSpace(chainName) == "" {
		return nil
	}

	base := strings.TrimSuffix(baseURL, "/")

	println("head " + chainName + ": reading blocks from " + base)

	return func(ctx context.Context, hash chainhash.Hash) ([]byte, error) {
		status, raw, err := platform.GetBytes(ctx,
			base+"/block/"+chainName+"/"+hash.String(), 60*time.Second, 32<<20)

		if err != nil {
			return nil, err
		}

		switch status {
		case 200:
			return raw, nil
		case 404:
			return nil, nil
		default:
			return nil, fmt.Errorf("block service: HTTP %d", status)
		}
	}
}

// openHeaderCache points one chain's header source at the relay's cache.
//
// It is the same arrangement as the filter cache and for the same reason: a header is 80 bytes
// and the sidecar publishes one event per block, so the chain's headers are a relay read
// instead of a tunnel round trip. neutrino checks every header's proof of work and parent, so
// the relay can withhold and cannot forge.
func openHeaderCache(relayURL, chainName string) (neutrino.HeaderSource, func()) {
	relayURL = strings.TrimSpace(relayURL)

	if relayURL == "" || strings.TrimSpace(chainName) == "" {
		return nil, nil
	}

	cache, err := headercache.New(headercache.Config{
		Chain:  chainName,
		Relays: []string{relayURL},
		Dial:   func(url string) (relay.Transport, error) { return jsws.Dial(url) },
		Logf: func(format string, args ...any) {
			println("header cache: " + fmt.Sprintf(format, args...))
		},
	})

	if err != nil {
		println("head: no header cache (" + err.Error() + ")")

		return nil, nil
	}

	println("head " + chainName + ": reading block headers from " + relayURL + " when it has them")

	return cache.Headers, cache.Close
}

// openFilterCache points one chain's filter source at the relay's cache.
//
// The returned source is nil when there is no relay to ask, which is the normal
// case for a head dialed by a direct ws:// peer: the gateway answer is then the
// whole story and neutrino's own peer route does all the work. The second return
// is the shutdown for the connections, nil when nothing was opened.
func openFilterCache(relayURL, chainName string) (neutrino.FilterSource, func()) {
	relayURL = strings.TrimSpace(relayURL)

	if relayURL == "" || strings.TrimSpace(chainName) == "" {
		return nil, nil
	}

	cache, err := filtercache.New(filtercache.Config{
		Chain:  chainName,
		Relays: []string{relayURL},
		Dial:   func(url string) (relay.Transport, error) { return jsws.Dial(url) },
		Logf: func(format string, args ...any) {
			println("filter cache: " + fmt.Sprintf(format, args...))
		},
	})

	if err != nil {
		println("head: no filter cache (" + err.Error() + ")")

		return nil, nil
	}

	println("head " + chainName + ": reading compact filters from " + relayURL + " when it has them")

	return cache.Filters, cache.Close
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

// reportChainStore logs a chain store's anchor and tip, which is what decides whether a
// peer's headers can connect to it.
func reportChainStore(name string, store *idbstore.Store) {
	if anchor, ok := store.Anchor(); ok {
		println("head " + name + ": store anchor height=" + itoa(anchor.Height) +
			" hash=" + anchor.BlockHash.String() +
			" filter=" + anchor.FilterHeader.String())
	} else {
		println("head " + name + ": store has no anchor")
	}

	if tip, hash, ok := store.HeaderTip(); ok {
		println("head " + name + ": store tip height=" + itoa(tip) + " hash=" + hash.String())
	} else {
		println("head " + name + ": store has no headers")
	}
}

// openChainStoreFor opens a chain store that belongs to the profile's network.
//
// A store's anchor is installed once, by whichever profile opened it first, and it is
// never replaced. So a store first opened under a different network - a regtest anchor
// in the mainnet database, which is what the old regtest default produced - can never
// accept this network's headers: every header the peer sends fails to connect to the
// anchor, and the client reports "peer chain does not connect to the stored chain" for
// ever. No amount of syncing fixes it, and it is indistinguishable from a bad gateway
// unless the anchor is compared.
//
// Comparing it here makes the head self-healing: a store anchored to the wrong chain is
// deleted and reopened against this profile, which costs a re-verification and nothing
// else. The wallet's own documents live in a different database, so the same seed still
// finds the same coins.
func openChainStoreFor(ctx context.Context, name string, profile *chain.Profile) (*idbstore.Store, error) {
	want := anchorFor(profile)

	store, err := idbstore.Open(ctx, idbstore.Config{Chain: name})

	if err != nil {
		return nil, err
	}

	have, ok := store.Anchor()

	if !ok || anchorMatches(have, want) {
		return store, nil
	}

	println("head " + name + ": stored chain belongs to another network (anchor height=" +
		itoa(have.Height) + " hash=" + have.BlockHash.String() + "); clearing it")

	if err := store.Close(ctx); err != nil {
		return nil, err
	}

	if err := idbstore.Delete(ctx, "nostrino-"+name); err != nil {
		return nil, fmt.Errorf("clear a store from another network: %w", err)
	}

	if err := deleteChainMirror(name); err != nil {
		return nil, fmt.Errorf("clear the mirror of a store from another network: %w", err)
	}

	println("head " + name + ": old chain cleared; opening a fresh store")

	return idbstore.Open(ctx, idbstore.Config{Chain: name})
}

// anchorFor is the anchor a profile installs on a fresh store.
//
// It mirrors neutrino's own ensureAnchor: a checkpoint pins both a block and its filter
// header, and without one the anchor is the genesis block with no trusted filter header.
func anchorFor(profile *chain.Profile) neutrino.Anchor {
	if cp := profile.Checkpoint; cp != nil {
		return neutrino.Anchor{
			Height:       cp.Height,
			BlockHash:    cp.BlockHash,
			FilterHeight: int32(cp.Height),
			FilterHeader: cp.FilterHeader,
		}
	}

	return neutrino.Anchor{Height: 0, BlockHash: profile.GenesisHash, FilterHeight: -1}
}

// anchorMatches reports whether a stored anchor is the one this profile would install.
//
// The block hash alone is the test: two networks that share a genesis block share the
// chain below the fork, and a checkpoint is a specific block of one chain.
func anchorMatches(have, want neutrino.Anchor) bool {
	return have.Height == want.Height && have.BlockHash == want.BlockHash
}

// reportThrottled sends at most one progress line per second per chain.
//
// The chain client reports on every batch, which is far more often than a person can
// read; one line a second is enough to show a climb and cheap enough to send over the
// relay the page is already connected to.
func (d *engineDomain) reportThrottled(chain, text string) {
	now := time.Now()

	d.progressMu.Lock()
	if d.progressAt == nil {
		d.progressAt = map[string]time.Time{}
	}

	last, seen := d.progressAt[chain]

	if seen && now.Sub(last) < time.Second {
		d.progressMu.Unlock()

		return
	}

	d.progressAt[chain] = now
	d.progressMu.Unlock()

	d.reportProgress(text)
}

// peerSecretName is the sealed value a chain's primary gateway is kept under.
func peerSecretName(name string) (string, bool) {
	switch name {
	case "btc":
		return headSecretBTCPeer, true
	case "blake":
		return headSecretBlakePeer, true
	}

	return "", false
}

// heartbeat reports a phase every five seconds until the returned stop is called.
//
// It exists for the phases with no callback of their own. A bar that has said the same
// thing for four minutes is read as a frozen page, and a bar whose number keeps moving is
// read as work.
func (d *engineDomain) heartbeat(what string) func() {
	done := make(chan struct{})

	start := time.Now()

	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				d.reportProgress(what + " (" +
					itoa(uint32(time.Since(start).Round(time.Second).Seconds())) + "s)")
			}
		}
	}()

	return func() { close(done) }
}

// filterScanTimeout bounds the filter scan.
//
// The scan has no progress of its own and, on a back end that cannot answer, no failure
// either. A bound turns the second case into a reason the operator can act on instead of a
// page that has to be reloaded.
const filterScanTimeout = 3 * time.Minute

// syncWithTimeout runs one chain's scan and gives up after the bound.
func syncWithTimeout(dom *twdomain.Domain, name string, limit time.Duration) error {
	done := make(chan error, 1)

	go func() {
		_, err := dom.Sync(name, 0)
		done <- err
	}()

	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		return fmt.Errorf("the scan did not finish in %s: the gateway is not answering for this chain",
			limit)
	}
}

// scanHeartbeat reports the filter scan's position until the returned stop is called.
//
// The plain heartbeat said only that time was passing, which cannot distinguish a scan that is
// halfway through twenty thousand filters from one that has not moved. The domain reports the
// filter height it has reached, so the bar can show the climb, and a reader can see that a
// reload resumes from there rather than starting again.
func (d *engineDomain) scanHeartbeat(dom *twdomain.Domain, name string, tip uint32) func() {
	done := make(chan struct{})

	start := time.Now()

	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				at := uint32(0)

				if status, err := dom.Status(name); err == nil {
					at = status.Position.Filters
				}

				d.reportProgress("scanning " + name + " filters to " +
					itoa(at) + " of " + itoa(tip) + " (" +
					itoa(uint32(time.Since(start).Round(time.Second).Seconds())) + "s)")
			}
		}
	}()

	return func() { close(done) }
}
