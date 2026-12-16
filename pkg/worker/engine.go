package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	twdomain "git.smesh.lol/tinywallet/pkg/domain"
	"git.smesh.lol/tinywallet/pkg/mnemonic"

	"github.com/gjbrr/blake-swap/pkg/amount"
	"github.com/gjbrr/blake-swap/pkg/chain"
	"github.com/gjbrr/blake-swap/pkg/coord"
	"github.com/gjbrr/blake-swap/pkg/decimal"
	"github.com/gjbrr/blake-swap/pkg/fund"
	"github.com/gjbrr/blake-swap/pkg/model"
	"github.com/gjbrr/blake-swap/pkg/nostr"
	"github.com/gjbrr/blake-swap/pkg/proto"
	"github.com/gjbrr/blake-swap/pkg/reconcile"
	"github.com/gjbrr/blake-swap/pkg/store"
	"github.com/gjbrr/blake-swap/pkg/swap"
	"github.com/gjbrr/blake-swap/pkg/view"

	"git.smesh.lol/nostrino/pkg/registry"
)

// Names the vault uses for the values the engine needs.
const (
	// SecretIdentity is the participant's Nostr secret key.
	SecretIdentity = "identity"
	// SecretProxy is the app server's proxy base URL, such as http://127.0.0.1:8787.
	SecretProxy = "proxy"
	// SecretWalletSnapshot is the head wallet's coin table and scan state, sealed
	// with the vault. It is what makes a restored head usable without rescanning
	// the swaps' history: the seed rebuilds the keys, this restores the coins.
	SecretWalletSnapshot = "head.wallet_snapshot"
)

// ErrNoNodePath is a deployment with no node to reach: a static host that serves the
// app but no /rpc/. It is a state, not a fault, and the answer is a head.
var ErrNoNodePath = errors.New(
	"this deployment serves no node RPC, so there is no chain data source: connect a head")

// The vault values holding this participant's wallet names.
//
// A participant has one signing wallet and one watch-only wallet per chain. It is not
// Alice's BLAKE wallet and Bob's Bitcoin wallet: that mapping belongs to a two-participant
// test rig on one node, and a real participant on one node needs their own name for each
// chain, in both roles.
const (
	SecretWalletBlake      = "wallet.blake"
	SecretWalletBTC        = "wallet.btc"
	SecretWalletBlakeWatch = "wallet.blake_watch"
	SecretWalletBTCWatch   = "wallet.btc_watch"
)

// SecretUISelected is the swap the person last opened.
//
// It is sealed with everything else rather than kept in the page: a reload starts with a
// locked vault, and the one thing that makes continuing easy is knowing which swap was
// being worked on. It is not a protocol fact, which is why it lives beside the settings.
const SecretUISelected = "ui.selected"

// Default wallet names, used until the participant sets their own.
const (
	defaultWalletBlake      = "blake"
	defaultWalletBTC        = "btc"
	defaultWalletBlakeWatch = "blake-watch"
	defaultWalletBTCWatch   = "btc-watch"
)

// engineDomain runs the engine's commands in the browser.
//
// It is the same engine the CLI drives, over the same store interface and the same node
// surface — the only difference is that its node connections point at the app server's
// proxy, and its records are sealed by the vault.
//
// Every command here is a case in one switch, and each returns the engine's answer
// unchanged: the browser may do less than the CLI, but it must never decide something the
// engine would have decided differently.
type engineDomain struct {
	head *headPlan
	// headEngine is the built head. Its wallet store is durable now, but
	// rebuilding it per command would still reopen the chain clients and the
	// gateway tunnel, so configureHead clears both only on a new plan.
	headEngine *swap.Engine
	headDomain *twdomain.Domain
	// headCloser flushes and stops the head wallet's background flusher when a
	// new plan replaces it.
	headCloser io.Closer
	// headMu guards the built head against the service goroutine: a rebuild or
	// a vault import must not close a wallet cache while a background sync is
	// still writing to it.
	headMu sync.Mutex
	// headLoop is whether the background chain service has been started.
	headLoop bool
	// commanding counts the commands in flight. The head service skips a pass while one
	// is running, because both share this thread.
	commanding int32

	// headShutdown closes the built head's chain clients and stores, in the
	// reverse order they were opened. It is a list of funcs rather than a
	// concrete store because the chain store type exists only in the wasm
	// build.
	headShutdown []func()
	// headStores keeps the two chain store handles a snapshot reads. The value
	// is the wasm store; only the wasm code asserts it.
	headStores map[string]any
	// mirrorMu guards mirrorAt, the last time each chain's OPFS mirror was
	// written. The mirror is an installed app's recoverable copy of chain data,
	// not a live store, so it is throttled rather than written per block.
	mirrorMu sync.Mutex
	mirrorAt map[string]time.Time
	vault    *vaultDomain
	// dialer is the relay seam the engine's coordination transport is built over. It
	// is the browser's own WebSocket, injectable so the domain can be tested.
	dialer nostr.Dialer
	// nodes are built per call from the vault's proxy address, so changing the proxy
	// takes effect without restarting the worker.
	btc, blake *chain.Node
	// mainnet caches the network read used to enable the taker signature checks.
	// nil means not read yet; the checks stay off if the read fails.
	mainnet *bool
	// noNodePath records that the page origin answered a chain read with "there is no
	// RPC proxy here". It is a fact about the deployment, learned once: a static host
	// serves no /rpc/, so every later attempt would be the same 405, and repeating it
	// per command costs a round trip and an error message to learn nothing.
	noNodePath bool
	// progressMu guards progressAt, the last time each chain reported progress.
	progressMu sync.Mutex
	progressAt map[string]time.Time
	// progress reports where a long command has got to. Nil means nowhere to report,
	// which is every build that is not the browser worker.
	progress func(text string)
	// gateways is the discovery seam: it asks one relay which gateways serve a
	// chain. It is a field rather than a direct call so the ranking and the head
	// configuration can be tested without a relay, and so the wasm build can
	// supply the browser's own WebSocket transport.
	gateways func(context.Context, string, string) ([]registry.Info, error)
}

// newEngineDomain builds the engine domain over a vault and a relay dialer.
func newEngineDomain(vault *vaultDomain, dialer nostr.Dialer) *engineDomain {
	return &engineDomain{vault: vault, dialer: dialer}
}

// The worker's relay budgets are larger than a headless client's.
//
// The worker is one thread, and the head's background service shares it: a chain pass the
// service is running keeps the JavaScript event loop from delivering a socket's open
// callback, so a connect that takes milliseconds waits for the pass to yield. Fifteen
// seconds is longer than any connect and shorter than a chain pass, which is how a click
// fails with "could not query any configured relay" minutes after the same read worked.
// The read budget is raised with it, because a read that starts as a pass begins has the
// same problem for the same reason.
const (
	relayTimeout     = 45 * time.Second
	relayDialTimeout = 90 * time.Second
)

// enterCommand and leaveCommand bracket every command the worker dispatches.
//
// They are counted at the dispatch, not here, because a market command publishes and reads
// over the same thread and needs the same protection from a background chain pass.
func (d *engineDomain) enterCommand() {
	if d == nil {
		return
	}

	atomic.AddInt32(&d.commanding, 1)
}

func (d *engineDomain) leaveCommand() {
	if d == nil {
		return
	}

	atomic.AddInt32(&d.commanding, -1)
}

// Handle runs one engine command.
func (d *engineDomain) Handle(ctx context.Context, request proto.Request) proto.Result {
	//
	// The wallet status is the one engine command that does not need the engine: it asks
	// the node which of this participant's wallets it can see, which is the question an
	// operator asks before any of the others can work.
	//
	if request.Command == "wallets.status" {
		return d.walletStatus(ctx, request)
	}

	//
	// Creating a wallet is the other command that does not need the engine: it needs the
	// node and the vault, exactly as the status read does, and demanding an identity and a
	// relay list first would refuse a first-run step for a reason nobody can act on.
	//
	if request.Command == "wallets.create" {
		if d.head != nil {
			// The head's wallets are derived from its two seeds; there is no
			// node wallet to create and no name to load.
			return failed(request.Command,
				fmt.Errorf("the head's wallets are derived from its seed; there is no node wallet to create"))
		}

		return d.createWallet(ctx, request)
	}

	// head.configure comes before any engine build: the first build is what
	// opens the two chains, and it cannot be the thing that needs the plan.
	if request.Command == "head.configure" {
		return d.configureHead(ctx, request)
	}

	if request.Command == "head.saved" {
		return d.headSaved(ctx, request)
	}

	if request.Command == "head.new-seed" {
		//
		// Two phrases, one per chain. A single phrase in both fields derives the same key
		// material on two chains, which is both confusing (the addresses look identical)
		// and wrong: the two wallets are separate coins and must not share a seed.
		//
		btc, err := mnemonic.New(12)

		if err != nil {
			return failed(request.Command, err)
		}

		blake, err := mnemonic.New(12)

		if err != nil {
			return failed(request.Command, err)
		}

		return proto.Result{Command: request.Command, OK: true, Text: btc + "\n" + blake}
	}

	// Discovery answers "which gateway" from the relay alone. The gateway's key is
	// published and the tunnel encrypts to it, so the only thing the operator has
	// to know is which relay to ask.
	if request.Command == "head.discover" {
		return d.discoverHead(ctx, request)
	}

	// A chain store that cannot be connected to the gateway's chain is cleared and
	// verified again; wallet state is untouched, so the same seed finds the same coins.
	if request.Command == "head.reveal-seed" {
		return d.headRevealSeed(ctx, request)
	}

	if request.Command == "head.chain-reset" {
		return d.headChainReset(ctx, request)
	}

	// Discovery answers "which gateway" from the relay alone. The gateway's key is
	// published and the tunnel encrypts to it, so the only thing the operator has
	// to know is which relay to ask.
	if request.Command == "head.discover" {
		return d.discoverHead(ctx, request)
	}

	// Chain snapshots act on a built head's two chain stores, so they need the
	// plan and the vault but no swap id.
	if request.Command == "chain.backup" {
		return d.chainBackup(ctx, request)
	}

	if request.Command == "chain.restore" {
		return d.chainRestore(ctx, request)
	}

	if request.Command == "head.sync" {
		if d.head == nil {
			return failed(request.Command, fmt.Errorf("no head configured"))
		}

		return d.headSync(ctx, request)
	}

	// A split forks a shared pre-fork coin onto BLAKE. It acts on the head's own
	// wallet, not on a node, so it is a head command rather than an engine one.
	if request.Command == "head.forkable" {
		return d.headForkable(ctx, request)
	}

	if request.Command == "head.fork" {
		return d.headFork(ctx, request)
	}

	if request.Command == "engine.status" {
		return d.status(ctx, request)
	}

	if request.Command == "engine.dashboard" {
		return d.dashboard(ctx, request)
	}

	if request.Command == "engine.resume-all" {
		return d.resumeAll(ctx, request)
	}

	//
	// The command and its arguments are checked before the vault is opened: a typo or a
	// missing argument is an operator's mistake, and reporting it as "swap not found" (or
	// as a locked vault) would send them looking in the wrong place.
	//
	if err := validateEngineArgs(request); err != nil {
		return failed(request.Command, err)
	}

	swapID := strings.TrimSpace(request.Args["swap_id"])

	engine, err := d.buildForCommand(ctx, request.Command, swapID)

	if err != nil {
		return failed(request.Command, err)
	}

	switch request.Command {
	case "engine.new":
		return d.newSwap(ctx, engine, request)

	case "engine.list":
		records, err := engine.List(ctx)

		if err != nil {
			return failed(request.Command, err)
		}

		if len(records) == 0 {
			return withView(proto.Result{Command: request.Command, OK: true, Text: "No swaps."},
				proto.SwapList{})
		}

		var (
			lines []string
			swaps []proto.SwapSummary
		)

		for _, record := range records {
			lines = append(lines, record.SwapID+"\t"+string(record.State))

			// A record's own report is not built here: list is a cheap read, and six
			// chain reads per record is not.
			swaps = append(swaps, view.Summary(record, roleFor(record, engine), nil))
		}

		return withView(proto.Result{
			Command: request.Command, OK: true, Text: strings.Join(lines, "\n"),
		}, proto.SwapList{Swaps: swaps})

	case "engine.show":
		record, err := engine.Show(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return withView(proto.Result{
			Command: request.Command, OK: true, Text: describeSwap(record),
		}, view.Summary(record, roleFor(record, engine), nil))

	case "engine.reconcile":
		report, err := engine.Reconcile(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		record, err := engine.Show(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return withView(proto.Result{
			Command: request.Command, OK: true, Text: describeReport(report),
		}, view.Summary(record, string(report.ProtocolRole), report))

	case "engine.next":
		action, class, reason, err := engine.Next(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return withView(proto.Result{
			Command: request.Command,
			OK:      true,
			Text:    string(action) + " (" + string(class) + "): " + reason,
		}, proto.ActionView{
			Command: request.Command, SwapID: swapID, Kind: string(action),
			DecisionClass: string(class), Reason: reason,
		})

	case "engine.publish-offer":
		result, err := engine.PublishOffer(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return actionResult(request, view.Message(
			view.Action(request.Command, swapID, "publish-offer"), result))

	case "engine.accept-offer":
		return d.acceptOffer(ctx, engine, request)

	case "engine.receive-accept":
		result, err := engine.ReceiveAccept(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return actionResult(request, view.Message(
			view.Action(request.Command, swapID, "receive-accept"), result))

	case "engine.fund-blake":
		result, err := engine.FundBlake(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return actionResult(request, view.Funding(
			view.Action(request.Command, swapID, "fund-blake"), result))

	case "engine.fund-btc":
		result, err := engine.FundBTC(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return actionResult(request, view.Funding(
			view.Action(request.Command, swapID, "fund-btc"), result))

	case "engine.verify-blake":
		if err := engine.VerifyBlake(ctx, swapID); err != nil {
			return failed(request.Command, err)
		}

		return actionResult(request, view.Action(request.Command, swapID, "verify-blake"))

	case "engine.verify-btc":
		if err := engine.VerifyBTC(ctx, swapID); err != nil {
			return failed(request.Command, err)
		}

		return actionResult(request, view.Action(request.Command, swapID, "verify-btc"))

	case "engine.claim-btc":
		return d.settlement(ctx, engine, request, swapID, "claim-btc", engine.ClaimBTC)

	case "engine.claim-blake":
		return d.settlement(ctx, engine, request, swapID, "claim-blake", engine.ClaimBlake)

	case "engine.refund-btc":
		return d.settlement(ctx, engine, request, swapID, "refund-btc", engine.RefundBTC)

	case "engine.refund-blake":
		return d.settlement(ctx, engine, request, swapID, "refund-blake", engine.RefundBlake)

	case "engine.extract-secret":
		//
		// The preimage is deliberately not returned. The engine records it in the
		// record, which is sealed, and that is where a key belongs: a value printed into
		// a document would be a secret in the DOM, and one that a screenshot would keep.
		//
		if _, err := engine.ExtractSecret(ctx, swapID); err != nil {
			return failed(request.Command, err)
		}

		action := view.Action(request.Command, swapID, "extract-secret")
		action.Details = []proto.ActionFact{
			{Label: "secret", Value: "extracted into the sealed record"},
		}

		return actionResult(request, action)

	case "engine.complete":
		if err := engine.Complete(ctx, swapID); err != nil {
			return failed(request.Command, err)
		}

		action := view.Action(request.Command, swapID, "complete")
		action.State = string(stateComplete)

		return actionResult(request, action)

	case "engine.sync-funding":
		d.enableTakerChecks(ctx, engine)
		result, err := engine.SyncFunding(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return actionResult(request, view.Sync(
			view.Action(request.Command, swapID, "sync-funding"), result))

	case "engine.sync-settlement":
		result, err := engine.SyncSettlement(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return actionResult(request, view.Sync(
			view.Action(request.Command, swapID, "sync-settlement"), result))

	case "engine.resume":
		d.enableTakerChecks(ctx, engine)
		result, err := engine.Resume(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return actionResult(request, view.Resume(
			view.Action(request.Command, swapID, "resume"), result))

	case "engine.publish-blake-funded":
		result, err := engine.AnnounceBlakeFunding(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return actionResult(request, view.Message(
			view.Action(request.Command, swapID, "publish-blake-funded"), result))

	case "engine.receive-blake-funded":
		d.enableTakerChecks(ctx, engine)
		result, err := engine.ReceiveBlakeFunding(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return actionResult(request, view.Message(
			view.Action(request.Command, swapID, "receive-blake-funded"), result))

	case "engine.publish-btc-funded":
		result, err := engine.AnnounceBTCFunding(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return actionResult(request, view.Message(
			view.Action(request.Command, swapID, "publish-btc-funded"), result))

	case "engine.receive-btc-funded":
		d.enableTakerChecks(ctx, engine)
		result, err := engine.ReceiveBTCFunding(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return actionResult(request, view.Message(
			view.Action(request.Command, swapID, "receive-btc-funded"), result))

	case "engine.publish-btc-claimed":
		result, err := engine.AnnounceBTCCLaimed(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return actionResult(request, view.Announcement(
			view.Action(request.Command, swapID, "publish-btc-claimed"), result))

	case "engine.receive-btc-claimed":
		result, err := engine.ReceiveBTCCLaimed(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return actionResult(request, view.Announcement(
			view.Action(request.Command, swapID, "receive-btc-claimed"), result))

	case "engine.publish-blake-claimed":
		result, err := engine.AnnounceBlakeClaimed(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return actionResult(request, view.Announcement(
			view.Action(request.Command, swapID, "publish-blake-claimed"), result))

	case "engine.receive-blake-claimed":
		result, err := engine.ReceiveBlakeClaimed(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return actionResult(request, view.Announcement(
			view.Action(request.Command, swapID, "receive-blake-claimed"), result))

	case "engine.publish-btc-refunded":
		result, err := engine.AnnounceBTCRefunded(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return actionResult(request, view.Announcement(
			view.Action(request.Command, swapID, "publish-btc-refunded"), result))

	case "engine.receive-btc-refunded":
		result, err := engine.ReceiveBTCRefunded(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return actionResult(request, view.Announcement(
			view.Action(request.Command, swapID, "receive-btc-refunded"), result))

	case "engine.recovery-plan":
		plan, err := engine.RecoveryPlan(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return withView(proto.Result{
			Command: request.Command, OK: true, Text: describeRecovery(plan),
		}, recoveryView(plan))

	case "engine.watch-htlc":
		status, err := engine.WatchHTLC(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		action := view.Action(request.Command, swapID, "watch-htlc")
		action.Details = []proto.ActionFact{
			{Label: "chain", Value: string(status.Chain)},
			{Label: "wallet", Value: status.Wallet},
			{Label: "address", Value: status.Address},
			{Label: "imported", Value: strconv.FormatBool(status.Imported)},
		}

		if status.Reason != "" {
			action.Reason = status.Reason
		}

		return actionResult(request, action)

	case "engine.refresh-timeouts":
		cleared := strings.EqualFold(strings.TrimSpace(request.Args["clear_stale_intent"]), "true")

		refresh, err := engine.RefreshTimeouts(ctx, swapID, cleared)

		if err != nil {
			return failed(request.Command, err)
		}

		action := view.Action(request.Command, swapID, "refresh-timeouts")
		action.Details = []proto.ActionFact{
			{Label: "BTC timeout", Value: heights(refresh.OldBTCTimeout, refresh.NewBTCTimeout)},
			{Label: "BLAKE timeout", Value: heights(refresh.OldBlakeTimeout, refresh.NewBlakeTimeout)},
			{Label: "BTC height", Value: strconv.FormatInt(refresh.BTCHeight, 10)},
			{Label: "BLAKE height", Value: strconv.FormatInt(refresh.BlakeHeight, 10)},
		}

		if len(refresh.ClearedIntents) > 0 {
			action.Details = append(action.Details, proto.ActionFact{
				Label: "cleared intents", Value: strings.Join(refresh.ClearedIntents, ", "),
			})
		}

		return actionResult(request, action)
	}

	return proto.Result{
		Command: request.Command,
		Error:   "unsupported engine command: " + request.Command,
	}
}

// stateComplete is the terminal checkpoint, named once so a typo is a compile error in
// the one place it is used.
const stateComplete = "COMPLETE"

// engineCommands is the client's engine surface.
//
// It is a table rather than a default case so an unknown command is refused before the
// vault is opened, and so the test-only `advance` cannot be reached by name at all.
var engineCommands = map[string]bool{
	"engine.new": true, "engine.list": true, "engine.show": true,
	"engine.reconcile": true, "engine.next": true, "engine.dashboard": true,
	"engine.status": true, "engine.publish-offer": true, "engine.accept-offer": true,
	"engine.receive-accept": true, "engine.fund-blake": true, "engine.fund-btc": true,
	"engine.verify-blake": true, "engine.verify-btc": true, "engine.claim-btc": true,
	"engine.claim-blake": true, "engine.refund-btc": true, "engine.refund-blake": true,
	"engine.extract-secret": true, "engine.complete": true, "engine.sync-funding": true,
	"engine.sync-settlement": true, "engine.resume": true, "engine.resume-all": true,
	"engine.recovery-plan": true, "engine.watch-htlc": true, "engine.refresh-timeouts": true,
	"engine.publish-blake-funded": true, "engine.receive-blake-funded": true,
	"engine.publish-btc-funded": true, "engine.receive-btc-funded": true,
	"engine.publish-btc-claimed": true, "engine.receive-btc-claimed": true,
	"engine.publish-blake-claimed": true, "engine.receive-blake-claimed": true,
	"engine.publish-btc-refunded": true, "engine.receive-btc-refunded": true,
	"wallets.status": true,
}

// commandsWithoutSwap are the ones that name no record.
var commandsWithoutSwap = map[string]bool{
	"engine.new": true, "engine.list": true, "engine.dashboard": true,
	"engine.status": true, "engine.resume-all": true, "wallets.status": true,
}

// validateEngineArgs checks a command's shape before any work is done.
func validateEngineArgs(request proto.Request) error {
	if !engineCommands[request.Command] {
		return fmt.Errorf("unsupported engine command: %s", request.Command)
	}

	if commandsWithoutSwap[request.Command] {
		return nil
	}

	if strings.TrimSpace(request.Args["swap_id"]) == "" {
		return fmt.Errorf("%s requires a swap id", strings.TrimPrefix(request.Command, "engine."))
	}

	if raw := strings.TrimSpace(request.Args["fee_rate"]); raw != "" {
		rate, err := decimal.Parse(raw)

		if err != nil {
			return fmt.Errorf("fee_rate must be a number of sat/vB")
		}

		if rate.IsNegative() || rate.IsZero() {
			return fmt.Errorf("fee_rate must be a positive number of sat/vB")
		}
	}

	return nil
}

// status renders both chain tips.
func (d *engineDomain) status(ctx context.Context, request proto.Request) proto.Result {
	//
	// A configured head is the wallet, and it reads both chains through its gateways.
	// The node proxy is the single-node arrangement and a static deployment has no
	// /rpc/ handler at all, so falling back to it here would issue two requests that
	// cannot succeed and spend the page's one command at a time budget doing it.
	//
	if d.head != nil {
		return d.headStatus(ctx, request)
	}

	engine, err := d.build(ctx)

	if err != nil {
		return failed(request.Command, err)
	}

	status, err := engine.Status(ctx)

	if err != nil {
		d.noteNoNode(err)

		if errors.Is(err, ErrNoNodePath) || d.noNodePath {
			return failed(request.Command, ErrNoNodePath)
		}

		return failed(request.Command, err)
	}

	return withView(proto.Result{
		Command: request.Command,
		OK:      true,
		Text: "BLAKE height: " + strconv.FormatInt(status.Blake, 10) +
			"\nBitcoin height: " + strconv.FormatInt(status.BTC, 10),
	}, proto.SetupView{
		Heights:      proto.HeightView{Blake: status.Blake, BTC: status.BTC},
		ProxyHealthy: true,
	})
}

// dashboard renders every record, classified.
func (d *engineDomain) dashboard(ctx context.Context, request proto.Request) proto.Result {
	engine, err := d.build(ctx)

	if err != nil {
		return failed(request.Command, err)
	}

	entries, err := engine.Dashboard(ctx)

	if err != nil {
		return failed(request.Command, err)
	}

	summary := swap.Classify(entries)
	summary.Archived = engine.Archive(ctx)
	summary.Unsolvable = engine.UnsolvableHTLCs(ctx)

	// A dashboard whose heights are unknown still lists the records; the heights are
	// the one part that may legitimately be missing.
	heights := proto.HeightView{}

	if status, err := engine.Status(ctx); err == nil {
		heights = proto.HeightView{Blake: status.Blake, BTC: status.BTC}
	}

	return withView(proto.Result{
		Command: request.Command, OK: true, Text: describeDashboard(summary),
	}, view.Dashboard(summary, summary.Archived, summary.Unsolvable, heights))
}

// resumeAll resumes every swap that has work.
func (d *engineDomain) resumeAll(ctx context.Context, request proto.Request) proto.Result {
	engine, err := d.build(ctx)

	if err != nil {
		return failed(request.Command, err)
	}

	results, err := engine.ResumeAll(ctx)

	if err != nil {
		return failed(request.Command, err)
	}

	actions := make([]proto.ActionView, 0, len(results))

	var lines []string

	for _, result := range results {
		actions = append(actions, view.Resume(
			view.Action(request.Command, result.SwapID, "resume-all"), result))

		lines = append(lines, result.SwapID+"\t"+string(result.Action)+"\t"+
			strconv.FormatBool(result.Performed))
	}

	if len(lines) == 0 {
		lines = []string{"nothing to resume"}
	}

	return withView(proto.Result{
		Command: request.Command, OK: true, Text: strings.Join(lines, "\n"),
	}, actions)
}

// newSwap creates a swap as protocol Alice.
func (d *engineDomain) newSwap(ctx context.Context, engine *swap.Engine, request proto.Request) proto.Result {
	blake, err := amount.ParseBlake(request.Args["blake"])

	if err != nil {
		return proto.Result{Command: request.Command, Error: "BLAKE amount: " + err.Error()}
	}

	sats, err := positiveSats(request.Args["sats"])

	if err != nil {
		return proto.Result{Command: request.Command, Error: err.Error()}
	}

	blakeTimeout, err := optionalHeight(request.Args["blake_timeout"])

	if err != nil {
		return failure(request.Command, err)
	}

	btcTimeout, err := optionalHeight(request.Args["btc_timeout"])

	if err != nil {
		return failure(request.Command, err)
	}

	//
	// Both deadlines or neither, checked here as well as in the engine: an operator who
	// typed one should hear about it before a chain read, and the engine's own refusal
	// stays the authority.
	//
	if (blakeTimeout > 0) != (btcTimeout > 0) {
		return proto.Result{
			Command: request.Command,
			Error:   "either supply both blake_timeout and btc_timeout, or supply neither",
		}
	}

	// A swap is created by Alice, so the engine's local role is Alice's for this call.
	engine.Role = store.Alice

	result, err := engine.New(ctx, swap.NewRequest{
		BlakeAmount:  blake,
		BTCSats:      sats,
		BlakeTimeout: blakeTimeout,
		BTCTimeout:   btcTimeout,
		NostrBobPub:  strings.TrimSpace(request.Args["peer"]),
		Random:       randomReader{},
	})

	if err != nil {
		return failed(request.Command, err)
	}

	return actionResult(request, view.NewSwap(
		view.Action(request.Command, result.Swap.SwapID, "new"), result))
}

// acceptOffer accepts an offer as protocol Bob.
func (d *engineDomain) acceptOffer(ctx context.Context, engine *swap.Engine, request proto.Request) proto.Result {
	swapID := strings.TrimSpace(request.Args["swap_id"])

	if swapID == "" {
		return proto.Result{Command: request.Command, Error: "accept-offer requires a swap id"}
	}

	accept := swap.AcceptRequest{
		SwapID:              swapID,
		ExpectedAlicePub:    strings.TrimSpace(request.Args["expected_alice"]),
		AllowUnpinnedAuthor: strings.EqualFold(strings.TrimSpace(request.Args["allow_unpinned"]), "true"),
	}

	if raw := strings.TrimSpace(request.Args["expected_blake"]); raw != "" {
		parsed, err := amount.ParseBlake(raw)

		if err != nil {
			return proto.Result{Command: request.Command, Error: "expected BLAKE amount: " + err.Error()}
		}

		accept.ExpectedBlakeAmount = &parsed
	}

	if raw := strings.TrimSpace(request.Args["expected_sats"]); raw != "" {
		parsed, err := positiveSats(raw)

		if err != nil {
			return proto.Result{Command: request.Command, Error: "expected BTC amount: " + err.Error()}
		}

		accept.ExpectedBTCSats = &parsed
	}

	// Accepting an offer is Bob's act, so the record will be Bob's.
	engine.Role = store.Bob

	result, err := engine.AcceptOffer(ctx, accept)

	if err != nil {
		return failed(request.Command, err)
	}

	return actionResult(request, view.Accept(
		view.Action(request.Command, swapID, "accept-offer"), result))
}

// settlement runs one claim or refund with the optional fee override.
func (d *engineDomain) settlement(
	ctx context.Context,
	engine *swap.Engine,
	request proto.Request,
	swapID, kind string,
	run func(context.Context, string) (*swap.SettlementResult, error),
) proto.Result {
	if raw := strings.TrimSpace(request.Args["fee_rate"]); raw != "" {
		rate, err := decimal.Parse(raw)

		if err != nil {
			return proto.Result{
				Command: request.Command,
				Error:   "fee_rate must be a number of sat/vB",
			}
		}

		engine.Settlement.FeeRate = &rate
	}

	result, err := run(ctx, swapID)

	if err != nil {
		return failed(request.Command, err)
	}

	return actionResult(request, view.Settlement(
		view.Action(request.Command, swapID, kind), result))
}

// walletStatus reports the four wallet names and whether the node can see them.
//
// It is the question a person asks before a funding command: a wallet name that the node
// does not have is the single most common reason a funding refuses, and the refusal on
// its own does not say which of the four is wrong.
func (d *engineDomain) walletStatus(ctx context.Context, request proto.Request) proto.Result {
	if d.head != nil {
		return d.headWalletStatus(ctx, request)
	}

	names, err := d.wallets(ctx)

	if err != nil {
		return failed(request.Command, err)
	}

	views := proto.WalletView{
		Blake: names[SecretWalletBlake], BTC: names[SecretWalletBTC],
		BlakeWatch: names[SecretWalletBlakeWatch], BTCWatch: names[SecretWalletBTCWatch],
		Visible: map[string]bool{},
		Slots:   walletSlotViews(names),
	}

	lines := []string{
		"BLAKE wallet:       " + views.Blake,
		"BTC wallet:         " + views.BTC,
		"BLAKE watch wallet: " + views.BlakeWatch,
		"BTC watch wallet:   " + views.BTCWatch,
	}

	if err := d.connect(ctx); err != nil {
		// The names are still worth reporting when the node is unreachable: the
		// configuration is a fact, the visibility is an observation. A deployment with
		// no node at all says that once rather than per command.
		if errors.Is(err, ErrNoNodePath) {
			lines = append(lines, "chain data: "+ErrNoNodePath.Error())
		} else {
			lines = append(lines, "node: "+err.Error())
		}

		for index := range views.Slots {
			views.Slots[index].State = "unknown"
		}

		return withView(proto.Result{
			Command: request.Command, OK: true, Text: strings.Join(lines, "\n"),
		}, views)
	}

	for index := range views.Slots {
		slot := &views.Slots[index]

		state, signing := d.slotState(ctx, *slot)

		slot.Loaded = state != "absent" && state != "unknown"
		slot.Signing = signing
		slot.State = state

		if slot.Loaded && slot.Name != "" {
			wallet := d.chainNode(slot.Chain).Bind(slot.Name)

			if balances, err := wallet.Balances(ctx); err == nil {
				if trusted, err := balances.TrustedAmount(); err == nil {
					slot.Balance = trusted.String()
				}
			}

			if address, err := wallet.NewAddress(ctx); err == nil {
				slot.Address = address
			}
		}

		views.Visible[slot.Name] = slot.Loaded

		lines = append(lines, slot.Label+": "+state)
	}

	return withView(proto.Result{
		Command: request.Command, OK: true, Text: strings.Join(lines, "\n"),
	}, views)
}

// walletSlotViews turns the four stored names into the four rows.
//
// The rows are the slots, not the names: a participant whose node has no BTC wallet still
// has an empty BTC row to fill, and a view built from names would simply omit it.
func walletSlotViews(names map[string]string) []proto.WalletSlotView {
	out := make([]proto.WalletSlotView, 0, 4)

	for _, argument := range []string{"blake", "btc", "blake_watch", "btc_watch"} {
		slot, err := walletSlotFor(argument)

		if err != nil {
			continue
		}

		out = append(out, proto.WalletSlotView{
			Slot: slot.argument, Label: slot.label, Chain: slot.chain,
			WatchOnly: slot.watch, Name: names[slot.secret], State: "unknown",
		})
	}

	return out
}

// slotState asks the node what one slot holds.
//
// "wrong type" is its own state rather than a variant of "loaded": a wallet of the wrong
// kind is the one case where the client should offer neither Create nor Load, and a person
// needs to be told which of the two things is wrong.
func (d *engineDomain) slotState(ctx context.Context, slot proto.WalletSlotView) (string, bool) {
	node := d.chainNode(slot.Chain)

	if node == nil || slot.Name == "" {
		return "absent", false
	}

	loaded, err := node.ListWallets(ctx)

	if err != nil {
		return "unknown", false
	}

	if !containsWallet(loaded, slot.Name) {
		return "absent", false
	}

	info, err := node.GetWalletInfo(ctx, slot.Name)

	if err != nil {
		return "unknown", false
	}

	spec := walletSlot{argument: slot.Slot, chain: slot.Chain, watch: slot.WatchOnly}

	if walletTypeMatches(spec, info) != nil {
		return "wrong type", info.Signing()
	}

	return "loaded", info.Signing()
}

// walletVisible asks the node whether it has a wallet with this name.
//
// The answer is a fact about the node, not about the engine: a wallet the node does not
// have is the most common reason a funding refuses, and the refusal on its own does not
// say which of the four names is the wrong one.
func (d *engineDomain) walletVisible(ctx context.Context, chainName, wallet string) bool {
	node := d.btc

	if chainName == "blake" || chainName == "blake-watch" {
		node = d.blake
	}

	if node == nil || wallet == "" {
		return false
	}

	loaded, err := node.WalletLoaded(ctx, wallet)

	return err == nil && loaded
}

// wallets reads the four names from the vault, filling in defaults.
func (d *engineDomain) wallets(ctx context.Context) (map[string]string, error) {
	names := map[string]string{
		SecretWalletBlake:      defaultWalletBlake,
		SecretWalletBTC:        defaultWalletBTC,
		SecretWalletBlakeWatch: defaultWalletBlakeWatch,
		SecretWalletBTCWatch:   defaultWalletBTCWatch,
	}

	if d.vault == nil || d.vault.store == nil {
		return nil, fmt.Errorf("the vault is locked")
	}

	for key := range names {
		value, err := d.vault.readSecret(ctx, key)

		if err != nil {
			return nil, err
		}

		if strings.TrimSpace(value) != "" {
			names[key] = strings.TrimSpace(value)
		}
	}

	return names, nil
}

// connect builds the two chain nodes from the vault's proxy address.
//
// It is separate from build because the wallet commands need the nodes and nothing else:
// creating a wallet does not need an identity, a relay list or a coordination mode, and a
// client that demanded them would refuse a first-run setup step for a reason the operator
// cannot act on.
func (d *engineDomain) connect(ctx context.Context) error {
	if d.noNodePath {
		return ErrNoNodePath
	}

	if d.vault == nil || d.vault.store == nil {
		return fmt.Errorf("the vault is locked")
	}

	//
	// A saved head is never overridden by the node path. The two commands that use
	// this - wallets.status and build - both check d.head first, but that check is
	// only true once the head has been built; a sealed head that has not been
	// restored yet would otherwise send these down the node path, where a static
	// deployment waits fifteen seconds on an RPC endpoint that does not exist
	// before failing.
	//
	if d.head == nil && d.vault.hasSealedHead(ctx) {
		return fmt.Errorf("a head is saved but not connected yet; it is built on unlock or by Connect head")
	}

	proxy, err := d.vault.proxyAddress(ctx)

	if err != nil {
		return err
	}

	if proxy == "" {
		return fmt.Errorf("no proxy address: set it with proxy.set")
	}

	d.btc, err = chain.New(chain.BTC, chain.Config{URL: proxy + "/rpc/btc"})

	if err != nil {
		return err
	}

	d.blake, err = chain.New(chain.Blake, chain.Config{URL: proxy + "/rpc/blake"})

	if err != nil {
		return err
	}

	return nil
}

// chainNode is the node for one chain, once connect has built them.
func (d *engineDomain) chainNode(name string) *chain.Node {
	if name == "blake" {
		return d.blake
	}

	return d.btc
}

// build assembles the engine from the vault.
func (d *engineDomain) build(ctx context.Context) (*swap.Engine, error) {
	if d.head != nil {
		if d.headEngine != nil {
			return d.headEngine, nil
		}

		return d.buildHead(ctx)
	}

	if d.vault == nil || d.vault.store == nil {
		return nil, fmt.Errorf("the vault is locked")
	}

	if err := d.connect(ctx); err != nil {
		return nil, err
	}

	identity, err := d.identity(ctx)

	if err != nil {
		return nil, err
	}

	engine := swap.NewEngine(d.vault.store, d.vault.intents(), d.blake, d.btc)

	//
	// The engine's coordination transport is the same relay transport the
	// coordination domain publishes with, so `Announce*` and `Receive*` work
	// unchanged in the browser: the only difference from the CLI is where the
	// socket and the identity come from.
	//
	relays, err := readRelayList(ctx, d.vault)

	if err != nil {
		return nil, err
	}

	mode, err := d.mode(ctx)

	if err != nil {
		return nil, err
	}

	engine.Transport = &coord.NostrTransport{
		Client: &nostr.Client{
			Dialer: d.dialer, Relays: relays, Cache: nostr.NewMemoryCache(), AuthKey: identity,
			Timeout: relayTimeout, DialTimeout: relayDialTimeout,
		},
		Identity: identity,
	}

	names, err := d.wallets(ctx)

	if err != nil {
		return nil, err
	}

	engine.Identity = identity
	engine.Mode = mode
	engine.BlakeWallet = names[SecretWalletBlake]
	engine.BTCWallet = names[SecretWalletBTC]
	engine.BlakeWatchWallet = names[SecretWalletBlakeWatch]
	engine.BTCWatchWallet = names[SecretWalletBTCWatch]

	//
	// The protocol role is not a setting. Every command that has a swap derives it from
	// that record's identity pins before it runs, because a person is Alice in one swap
	// and Bob in another and a client that made them choose would be offering them
	// actions the engine then refuses.
	//
	engine.Role = store.Alice

	return engine, nil
}

// enableTakerChecks turns on the funding-signature checks when the proxy's
// node is on Bitcoin mainnet. It is called only on the receive-funding path, so
// a status or dashboard read does not pay an extra chain round trip. Regtest
// has no shared history and its node wallet signs legacy, so the checks stay
// off there.
func (d *engineDomain) enableTakerChecks(ctx context.Context, engine *swap.Engine) {
	if engine == nil || d.btc == nil {
		return
	}

	if d.mainnet == nil {
		info, err := d.btc.ChainInfo(ctx)

		if err != nil {
			return
		}

		mainnet := info.Chain == "main"
		d.mainnet = &mainnet
	}

	if *d.mainnet {
		engine.RequireUnifiedBlake = true
		engine.RequireLegacyBTC = true
	}
}

// buildFor is buildForCommand without a command name, for a caller that only reads.
func (d *engineDomain) buildFor(ctx context.Context, swapID string) (*swap.Engine, error) {
	return d.buildForCommand(ctx, "", swapID)
}

// buildForCommand assembles the engine and adopts the record's protocol role.
//
// One command is special: accepting an offer by id is how a record comes to exist, so a
// missing record is the normal state for it rather than an error. Accepting is Bob's act, so
// that is the role it runs as, and the engine's own role proof still refuses a swap somebody
// else already accepted.
func (d *engineDomain) buildForCommand(ctx context.Context, command, swapID string) (*swap.Engine, error) {
	engine, err := d.build(ctx)

	if err != nil {
		return nil, err
	}

	if swapID == "" {
		return engine, nil
	}

	record, err := engine.Show(ctx, swapID)

	if err != nil {
		if command == "engine.accept-offer" {
			engine.Role = store.Bob

			return engine, nil
		}

		return nil, err
	}

	role, _, err := swap.LocalRole(record, engine.Identity.PublicKey())

	if err != nil {
		//
		// A record with no coordination pins at all was written by this client before
		// the counterparty was known — a FILE-transport handshake, or a record seeded by a
		// test. There is nothing to derive from, so the role the vault recorded for it is
		// the evidence, and Alice is the fallback because a record is created by Alice.
		//
		// A record that does pin somebody, and not us, keeps the engine's refusal: that
		// record belongs to another participant.
		//
		if record.NostrAlicePub != nil || record.NostrBobPub != nil {
			return nil, err
		}

		role = store.Alice

		if stored, storedErr := d.recordedRole(ctx, swapID); storedErr == nil && stored != "" {
			role = stored
		}
	}

	engine.Role = role

	return engine, nil
}

// recordedRole is the role the vault recorded when this swap was first saved.
//
// It is empty for a vault written before the role tag existed, and for a store that does
// not keep one at all; the caller falls back to the record's pins, which are the authority.
func (d *engineDomain) recordedRole(ctx context.Context, swapID string) (string, error) {
	if d.vault == nil || d.vault.store == nil {
		return "", fmt.Errorf("the vault is locked")
	}

	return d.vault.store.Role(ctx, swapID)
}

// roleFor is a record's role for a display path that must not fail.
func roleFor(record *model.Swap, engine *swap.Engine) string {
	if record == nil || engine == nil || engine.Identity == nil {
		return ""
	}

	role, _, err := swap.LocalRole(record, engine.Identity.PublicKey())

	if err != nil {
		return ""
	}

	return role
}

// mode is the configured coordination confidentiality mode.
func (d *engineDomain) mode(ctx context.Context) (nostr.Mode, error) {
	stored, err := d.vault.readSecret(ctx, SecretEncryption)

	if err != nil {
		return "", err
	}

	return nostr.ParseMode(stored)
}

// identity reads the participant's Nostr key from the vault.
func (d *engineDomain) identity(ctx context.Context) (*nostr.Key, error) {
	secret, err := d.vault.readSecret(ctx, SecretIdentity)

	if err != nil {
		return nil, err
	}

	if secret == "" {
		return nil, fmt.Errorf("no participant identity: set it with identity.set")
	}

	return nostr.NewKey(secret)
}

// withView attaches a view to a result, reporting an encoding failure as the command's
// failure: a command whose answer the page cannot read did not do its job.
func withView(result proto.Result, v any) proto.Result {
	withData, err := proto.WithData(result, v)

	if err != nil {
		return proto.Result{Command: result.Command, Error: err.Error()}
	}

	return withData
}

// actionResult renders an action and its view.
func actionResult(request proto.Request, action proto.ActionView) proto.Result {
	return withView(proto.Result{
		Command: request.Command, OK: true, Text: describeAction(action),
	}, action)
}

// describeAction is the one-line answer a terminal or a log wants.
func describeAction(action proto.ActionView) string {
	parts := []string{action.Kind}

	if action.SwapID != "" {
		parts = append(parts, action.SwapID)
	}

	if action.TxID != "" {
		parts = append(parts, action.TxID)
	}

	if action.State != "" {
		parts = append(parts, action.State)
	}

	if action.Message != "" {
		parts = append(parts, action.Message)
	}

	return strings.Join(parts, " ")
}

// failure renders a validation error.
func failure(command string, err error) proto.Result {
	return proto.Result{Command: command, Error: err.Error()}
}

// positiveSats parses a whole, positive satoshi count.
func positiveSats(raw string) (int64, error) {
	value, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)

	if err != nil || value <= 0 {
		return 0, fmt.Errorf("must be a positive whole number of satoshis")
	}

	return value, nil
}

// optionalHeight parses an optional block height.
func optionalHeight(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)

	if raw == "" {
		return 0, nil
	}

	value, err := strconv.ParseInt(raw, 10, 64)

	if err != nil || value < 0 {
		return 0, fmt.Errorf("a timeout must be a non-negative block height")
	}

	return value, nil
}

// heights renders a replaced height pair.
func heights(old, updated int64) string {
	if old == updated {
		return strconv.FormatInt(updated, 10) + " (unchanged)"
	}

	return strconv.FormatInt(old, 10) + " -> " + strconv.FormatInt(updated, 10)
}

// recoveryView renders a recovery plan.
func recoveryView(plan *swap.RecoveryPlan) proto.RecoveryView {
	if plan == nil {
		return proto.RecoveryView{}
	}

	out := proto.RecoveryView{
		SwapID: plan.SwapID, State: string(plan.State), Role: plan.Role,
	}

	for _, leg := range plan.Legs {
		rendered := proto.RecoveryLegView{
			Chain:          string(leg.Chain),
			Descriptor:     leg.Descriptor,
			Address:        leg.Address,
			Amount:         strconv.FormatInt(leg.Amount, 10),
			FundingTxID:    leg.FundingTxID,
			Timeout:        leg.Timeout,
			OurClaimKey:    leg.OurClaimKey,
			OurRefundKey:   leg.OurRefundKey,
			SolvableWallet: leg.SolvableWallet,
			Reason:         leg.Reason,
		}

		if leg.FundingVout != nil {
			rendered.FundingVout = int64(*leg.FundingVout)
		}

		if leg.Solvable != nil {
			rendered.Solvable = *leg.Solvable

			rendered.Known = true
		}

		out.Legs = append(out.Legs, rendered)
	}

	return out
}

// describeRecovery renders a plan as text.
func describeRecovery(plan *swap.RecoveryPlan) string {
	if plan == nil {
		return "no plan"
	}

	var lines []string

	lines = append(lines, "swap id: "+plan.SwapID, "state: "+string(plan.State), "role: "+plan.Role)

	for _, leg := range plan.Legs {
		line := string(leg.Chain) + ": " + leg.Address

		if leg.Solvable != nil {
			if *leg.Solvable {
				line += " (solvable)"
			} else {
				line += " (not solvable)"

				if leg.Reason != "" {
					line += ": " + leg.Reason
				}
			}
		}

		lines = append(lines, line)
	}

	return strings.Join(lines, "\n")
}

// describeDashboard renders the dashboard as text.
func describeDashboard(state swap.Dashboard) string {
	groups := []struct {
		name    string
		entries []swap.DashboardEntry
	}{
		{"active", state.Active},
		{"attention", state.Attention},
		{"settled", state.Settled},
	}

	var lines []string

	for _, group := range groups {
		for _, entry := range group.entries {
			lines = append(lines, group.name+"\t"+entry.SwapID+"\t"+string(entry.State)+"\t"+
				entry.Outcome+"\t"+string(entry.Action))
		}
	}

	if len(lines) == 0 {
		return "No swaps."
	}

	return strings.Join(lines, "\n")
}

// describeSwap renders a record's facts as text, for the page's log.
func describeSwap(record *model.Swap) string {
	if record == nil {
		return ""
	}

	lines := []string{
		"swap id: " + record.SwapID,
		"state: " + string(record.State),
		"BLAKE: " + amount.Blake(record.BlakeAmountBaseUnits).Format(),
		"BTC sats: " + strconv.FormatInt(record.BTCSats, 10),
		"secret hash: " + record.SecretHash,
		"BTC timeout: " + strconv.FormatInt(record.BTCTimeout, 10),
		"BLAKE timeout: " + strconv.FormatInt(record.BlakeTimeout, 10),
	}

	return strings.Join(lines, "\n")
}

// describeReport renders a reconciliation report as text.
func describeReport(report *reconcile.Report) string {
	if report == nil {
		return ""
	}

	var builder strings.Builder

	builder.WriteString("swap id: " + report.SwapID + "\n")
	builder.WriteString("role: " + string(report.ProtocolRole) + "\n")
	builder.WriteString("state: " + string(report.CheckpointState) + "\n")
	builder.WriteString("BLAKE: " + string(report.Blake.Status))

	if report.Blake.Branch != reconcile.BranchNone {
		builder.WriteString(" / " + string(report.Blake.Branch))
	}

	builder.WriteString("\nBTC: " + string(report.BTC.Status))

	if report.BTC.Branch != reconcile.BranchNone {
		builder.WriteString(" / " + string(report.BTC.Branch))
	}

	builder.WriteString("\nclass: " + string(report.DecisionClass))
	builder.WriteString("\nnext action: " + string(report.NextAction))
	builder.WriteString("\nreason: " + report.Reason)

	return builder.String()
}

// intents returns the funding-intent store the engine needs.
//
// Funding intents are short-lived and belong to a funding operation, which is a
// host-side action in this client; an in-memory store keeps the read-only commands
// working without inventing a second durable format.
func (d *vaultDomain) intents() fund.Store { return fund.NewMemStore() }

// The sealed head configuration. The seed phrases are sealed with the vault key,
// the same as the identity; a reload that unlocks the vault can rebuild the head
// without the operator re-entering them.
const (
	headSecretBTCPhrase   = "head.btc_phrase"
	headSecretBlakePhrase = "head.blake_phrase"
	headSecretBTCPeer     = "head.btc_peer"
	headSecretBlakePeer   = "head.blake_peer"
	headSecretNetwork     = "head.network"
	headSecretHRP         = "head.hrp"
	headSecretRelay       = "head.relay"
	headSecretFallbacks   = "head.fallbacks."
	headSecretBlocks      = "head.blocks."
)

// configureHead selects the in-browser head. The engine is rebuilt from the
// domain on the next command, so no explicit invalidation is needed.
//
// The seed phrases and the two nostrino peers are the whole head
// configuration: everything else (network, address prefix) has a demo default.
func (d *engineDomain) configureHead(ctx context.Context, request proto.Request) proto.Result {
	plan := &headPlan{
		Network: request.Args["network"],
		HRP:     request.Args["hrp"],
		Relay:   strings.TrimSpace(request.Args["relay"]),
		Phrases: map[string]string{
			"btc":   strings.TrimSpace(request.Args["btc_phrase"]),
			"blake": strings.TrimSpace(request.Args["blake_phrase"]),
		},
		Peers: map[string]string{
			"btc":   strings.TrimSpace(request.Args["btc_peer"]),
			"blake": strings.TrimSpace(request.Args["blake_peer"]),
		},
	}

	// A field the operator left empty falls back to the sealed value. That is
	// what makes a reload cheap: unlock the vault, press Connect head, and the
	// seeds and gateways come back without being in the page.
	if d.vault != nil {
		if plan.Phrases["btc"] == "" {
			plan.Phrases["btc"], _ = d.vault.readSecret(ctx, headSecretBTCPhrase)
		}

		if plan.Phrases["blake"] == "" {
			plan.Phrases["blake"], _ = d.vault.readSecret(ctx, headSecretBlakePhrase)
		}

		if plan.Peers["btc"] == "" {
			plan.Peers["btc"], _ = d.vault.readSecret(ctx, headSecretBTCPeer)
		}

		if plan.Peers["blake"] == "" {
			plan.Peers["blake"], _ = d.vault.readSecret(ctx, headSecretBlakePeer)
		}

		if plan.Network == "" {
			plan.Network, _ = d.vault.readSecret(ctx, headSecretNetwork)
		}

		if plan.HRP == "" {
			plan.HRP, _ = d.vault.readSecret(ctx, headSecretHRP)
		}
	}

	// Mainnet is the default because the deployed app is a mainnet client. The
	// development rig names regtest explicitly through -head-config, so a head
	// that says nothing about its network is not the rig.
	if plan.Network == "" {
		plan.Network = "mainnet"
	}

	if plan.HRP == "" {
		plan.HRP = "bc"
	}

	if plan.Relay == "" && d.vault != nil {
		plan.Relay, _ = d.vault.readSecret(ctx, headSecretRelay)
	}

	//
	// Both seeds are required, and the refusal names the button rather than the argument.
	// A head sealed with empty phrases reported success and then failed every chain read
	// with "seed phrase and peer are both required", and the reveal could only say the head
	// held no seed phrases: an operator who had not pressed New seed was left with a head
	// that looked connected and had no wallet.
	//
	for _, name := range []string{"btc", "blake"} {
		if strings.TrimSpace(plan.Phrases[name]) != "" {
			continue
		}

		return failed(request.Command, fmt.Errorf(
			"the %s seed is empty: press New seed to make two, or paste a phrase into its field, then press Connect head",
			nameLabel(name)))
	}

	for _, name := range []string{"btc", "blake"} {
		if plan.Peers[name] != "" {
			continue
		}

		// A peer is an override. Without one the relay answers which gateway serves
		// the chain, which is the difference between the operator pasting routing
		// information and the app working out where the chain data is.
		if plan.Relay == "" {
			return failed(request.Command,
				fmt.Errorf("head.configure needs btc_phrase and blake_phrase, plus either a relay or both btc_peer and blake_peer"))
		}

		peers, err := discoverGateways(ctx, d.gatewayLookup(), plan.Relay, name)

		if err != nil {
			return failed(request.Command, err)
		}

		plan.Peers[name], err = choosePeer(peers[0], plan.Relay, name)

		if err != nil {
			return failed(request.Command, err)
		}

		// The gateway that serves the chain is the one that knows where the block service
		// beside it is, so the address comes from the same advertisement the peer did.
		if announced := strings.TrimSpace(peers[0].Blocks[name]); announced != "" {
			if plan.Blocks == nil {
				plan.Blocks = map[string]string{}
			}

			plan.Blocks[name] = announced
		}

		// Every other candidate is kept, in rank order, so a gateway whose node serves
		// no compact filters is skipped at build time instead of burning a minute on a
		// request that will never be answered.
		if plan.Fallbacks == nil {
			plan.Fallbacks = map[string][]string{}
		}

		for _, candidate := range peers[1:] {
			uri, err := choosePeer(candidate, plan.Relay, name)

			if err != nil {
				continue
			}

			plan.Fallbacks[name] = append(plan.Fallbacks[name], uri)
		}
	}

	// Persist what was supplied, so the next load needs only the vault unlock.
	// A failure here is not a reason to refuse a working head: the operator can
	// still connect now and fix the vault later. It is, however, a reason to stop
	// claiming the plan was saved: a locked vault or a full quota means the next
	// load finds nothing and the head has to be configured again.
	var sealErr error

	seal := func(name, value string) {
		if sealErr != nil {
			return
		}

		sealErr = d.vault.writeSecret(ctx, name, value)
	}

	if d.vault != nil {
		seal(headSecretBTCPhrase, plan.Phrases["btc"])
		seal(headSecretBlakePhrase, plan.Phrases["blake"])
		seal(headSecretBTCPeer, plan.Peers["btc"])
		seal(headSecretBlakePeer, plan.Peers["blake"])
		seal(headSecretNetwork, plan.Network)
		seal(headSecretHRP, plan.HRP)
		seal(headSecretRelay, plan.Relay)

		for _, name := range []string{"btc", "blake"} {
			seal(headSecretBlocks+name, plan.Blocks[name])
		}

		for _, name := range []string{"btc", "blake"} {
			seal(headSecretFallbacks+name, strings.Join(plan.Fallbacks[name], " "))
		}
	}

	d.head = plan
	d.headEngine = nil
	d.headDomain = nil

	text := "head configured: " + plan.Network + ", hrp " + plan.HRP +
		", relay " + plan.Relay + ", peers " + plan.Peers["btc"] + " / " + plan.Peers["blake"]

	if sealErr != nil {
		text += "\nhead: the vault did not save this plan: " + sealErr.Error() +
			"; it will be lost on reload"
	}

	return proto.Result{
		Command: request.Command, OK: true,
		Text: text,
	}
}

// noteNoNode records that a chain read found no RPC proxy at the page's origin.
//
// The signal is the browser transport's own refusal, which names the URL and the 405.
// Matching on the text is deliberate: the alternative is a typed error threaded through
// chain and rpc for one caller, and the cost of a wrong match is only that the node path
// is retried (it is never skipped, because the flag is set only after a real refusal was
// seen).
func (d *engineDomain) noteNoNode(err error) {
	if err == nil {
		return
	}

	if strings.Contains(err.Error(), "no RPC proxy at") {
		d.noNodePath = true
	}
}

// hasSealedHead reports whether the vault holds a complete sealed head plan.
func (d *vaultDomain) hasSealedHead(ctx context.Context) bool {
	if d == nil || d.store == nil {
		return false
	}

	for _, name := range []string{
		headSecretBTCPhrase, headSecretBlakePhrase,
		headSecretBTCPeer, headSecretBlakePeer,
	} {
		value, _ := d.readSecret(ctx, name)

		if value == "" {
			return false
		}
	}

	return true
}

// restoreHead rebuilds the head plan from the sealed values and connects it.
//
// The plan is sealed so a reload needs only the vault passphrase, but nothing read
// it back: configureHead wrote the phrases, peers, network and prefix, and a fresh
// page load started in node mode until the operator pressed Connect head again. A
// head that has to be reconnected after every reload is a head that spends its first
// commands asking a static host for /rpc/ and failing.
//
// It reports whether a head was restored, so a caller can tell "no head is saved"
// from "the saved head failed to build".
func (d *engineDomain) restoreHead(ctx context.Context) (bool, error) {
	if d.vault == nil || d.vault.store == nil {
		return false, fmt.Errorf("no vault is open, so no head could be looked for")
	}

	if d.head != nil {
		return true, nil
	}

	btc, _ := d.vault.readSecret(ctx, headSecretBTCPhrase)
	blake, _ := d.vault.readSecret(ctx, headSecretBlakePhrase)
	btcPeer, _ := d.vault.readSecret(ctx, headSecretBTCPeer)
	blakePeer, _ := d.vault.readSecret(ctx, headSecretBlakePeer)

	//
	// Which value is missing is the whole diagnostic. "No head" with four empty
	// names is a vault that never had one; "no head" with three of four present is
	// a seal that failed partway, and the two need different answers. Reporting
	// the missing names turns a silent fall back to node mode into a sentence an
	// operator can act on.
	//
	missing := make([]string, 0, 4)

	for _, item := range []struct {
		name  string
		value string
	}{
		{headSecretBTCPhrase, btc},
		{headSecretBlakePhrase, blake},
		{headSecretBTCPeer, btcPeer},
		{headSecretBlakePeer, blakePeer},
	} {
		if item.value == "" {
			missing = append(missing, item.name)
		}
	}

	if len(missing) > 0 {
		return false, fmt.Errorf("no saved head: the vault has no %s", strings.Join(missing, ", "))
	}

	network, _ := d.vault.readSecret(ctx, headSecretNetwork)
	hrp, _ := d.vault.readSecret(ctx, headSecretHRP)
	relay, _ := d.vault.readSecret(ctx, headSecretRelay)

	fallbacks := map[string][]string{}
	blocks := map[string]string{}

	for _, name := range []string{"btc", "blake"} {
		sealed, _ := d.vault.readSecret(ctx, headSecretFallbacks+name)

		for _, uri := range strings.Fields(sealed) {
			fallbacks[name] = append(fallbacks[name], uri)
		}

		blocks[name], _ = d.vault.readSecret(ctx, headSecretBlocks+name)
	}

	d.head = &headPlan{
		Network:   network,
		HRP:       hrp,
		Relay:     relay,
		Phrases:   map[string]string{"btc": btc, "blake": blake},
		Peers:     map[string]string{"btc": btcPeer, "blake": blakePeer},
		Fallbacks: fallbacks,
		Blocks:    blocks,
	}
	d.headEngine = nil
	d.headDomain = nil

	//
	// The plan is restored; the head is not built here.
	//
	// Building it verifies the chain, and the first verification of a mainnet chain is
	// minutes of headers and filters. Doing that inside vault.unlock made the unlock
	// command - the one the operator is watching, and the one that gates every other
	// control - wait for a chain sync, which reads as a hung page. The plan is enough
	// for unlock to answer; the first command that needs a chain builds it, and its own
	// result reports what happened.
	//
	return true, nil
}

// headSaved reports whether the vault holds the head's seeds and gateways.
//
// It says only whether the values exist, never what they are: the page uses it
// to decide whether Connect head can run with empty fields after an unlock.
func (d *engineDomain) headSaved(ctx context.Context, request proto.Request) proto.Result {
	if d.vault == nil {
		return proto.Result{Command: request.Command, OK: true, Text: "no saved head"}
	}

	btc, _ := d.vault.readSecret(ctx, headSecretBTCPhrase)
	blake, _ := d.vault.readSecret(ctx, headSecretBlakePhrase)
	btcPeer, _ := d.vault.readSecret(ctx, headSecretBTCPeer)

	if btc == "" || blake == "" || btcPeer == "" {
		return proto.Result{Command: request.Command, OK: true, Text: "no saved head"}
	}

	return proto.Result{Command: request.Command, OK: true, Text: "saved head available"}
}

// nameLabel is a chain's name as the head card shows it.
func nameLabel(name string) string {
	if name == "blake" {
		return "BLAKE"
	}

	return "BTC"
}
