//go:build js && wasm

package page

import (
	"strconv"
	"strings"
	"time"

	"git.smesh.lol/tiny-spawn"

	"github.com/gjbrr/blake-swap/pkg/proto"
)

// Chans is the page domain's fixed channel set. Per the tiny-spawn rules it is
// bound at spawn and never changes: the link carries worker messages and UI
// carries commands from the document's controls.
type Chans struct {
	Link tinyspawn.Duplex[proto.Envelope]
	UI   <-chan string
	Stop tinyspawn.Breaker
}

// UICmd is the command a DOM control sends. The string crosses from JavaScript,
// which is the realm boundary, so keep the vocabulary tiny and named rather than
// accepting arbitrary text.
//
// A command may carry one argument after a colon — a swap id, an offer id, a market
// action — because a list row's button is created from data and there is no input field
// to read the value from. The command is still this page's own vocabulary; nothing
// outside can inject one.
type UICmd = string

// The views. A name is both the body's data-view value and the button that opens it.
const (
	ViewSetup        = "setup"
	ViewMarket       = "market"
	ViewSwaps        = "swaps"
	ViewSwap         = "swap"
	ViewActivity     = "activity"
	ViewSettings     = "settings"
	ViewCoordination = "coordination"
	ViewDiagnostics  = "diagnostics"
)

// The rest of the vocabulary. Each name is a control in index.html and a case in
// handleUI; a control with no case is logged and ignored rather than guessing.
const (
	UICmdPing         UICmd = "ping"
	UICmdVaultTest    UICmd = "vault-selftest"
	UICmdDismissError UICmd = "dismiss-error"

	UICmdVaultCreate UICmd = "vault-create"
	UICmdVaultReset  UICmd = "vault-reset"
	// Deleting a vault is the one irreversible action in the page, so the button opens a
	// warning and a second press is what actually deletes. The worker refuses the request
	// without the word as well, so the guard is not the UI's alone.
	UICmdVaultDeleteConfirm UICmd = "vault-delete-confirm"
	UICmdVaultDeleteCancel  UICmd = "vault-delete-cancel"
	// UICmdDismissBusy is the veil's own escape hatch. It is handled by the page and
	// never reaches the worker, because a stuck veil means the worker is the side that
	// stopped answering.
	UICmdDismissBusy UICmd = "dismiss-busy"
	UICmdVaultUnlock UICmd = "vault-unlock"
	UICmdVaultLock   UICmd = "vault-lock"
	UICmdVaultExport UICmd = "vault-export"
	UICmdVaultImport UICmd = "vault-import"

	// Chain snapshots are public chain data, separate from the vault: one chain
	// at a time, so a participant can hand over a chain without handing over a
	// wallet.
	UICmdChainBackupBTC   UICmd = "chain-backup-btc"
	UICmdChainBackupBlake UICmd = "chain-backup-blake"
	UICmdChainRestore     UICmd = "chain-restore"

	UICmdIdentityStatus   UICmd = "identity-status"
	UICmdIdentitySet      UICmd = "identity-set"
	UICmdIdentityGenerate UICmd = "identity-generate"

	UICmdProxyStatus UICmd = "proxy-status"
	UICmdProxySet    UICmd = "proxy-set"

	UICmdWalletsStatus UICmd = "wallets-status"
	UICmdWalletsSet    UICmd = "wallets-set"

	UICmdHeadConfigure  UICmd = "head-configure"
	UICmdHeadDiscover   UICmd = "head-discover"
	UICmdHeadChainReset UICmd = "head-chain-reset"
	// The seeds are the wallets. They are shown only on request, behind a warning that
	// says what reading them costs, and the request is answered from the vault that is
	// already open rather than from anything stored in the page.
	UICmdHeadRevealSeed    UICmd = "head-reveal-seed"
	UICmdHeadConfirmReveal UICmd = "head-confirm-reveal"
	UICmdHeadHideSeed      UICmd = "head-hide-seed"
	UICmdHeadSync          UICmd = "head-sync"
	UICmdHeadNewSeed       UICmd = "head-new-seed"
	UICmdHeadSaved         UICmd = "head-saved"
	UICmdHeadForkable      UICmd = "head-forkable"
	UICmdHeadFork          UICmd = "head-fork"

	UICmdEngineStatus    UICmd = "engine-status"
	UICmdEngineList      UICmd = "engine-list"
	UICmdEngineShow      UICmd = "engine-show"
	UICmdEngineReconcile UICmd = "engine-reconcile"
	UICmdEngineNext      UICmd = "engine-next"
	UICmdEngineDashboard UICmd = "engine-dashboard"
	UICmdEngineResumeAll UICmd = "engine-resume-all"
	UICmdEngineNew       UICmd = "engine-new"
	UICmdEngineAccept    UICmd = "engine-accept-offer"

	UICmdMarketRelays    UICmd = "market-relays"
	UICmdMarketSetRelays UICmd = "market-set-relays"
	UICmdMarketList      UICmd = "market-list"
	UICmdMarketMatches   UICmd = "market-matches"
	UICmdMarketPublish   UICmd = "market-publish"

	UICmdCoordOpen    UICmd = "coord-open"
	UICmdCoordSend    UICmd = "coord-send"
	UICmdCoordReceive UICmd = "coord-receive"
	UICmdCoordMode    UICmd = "coord-mode"
	UICmdCoordSetMode UICmd = "coord-set-mode"

	UICmdSwapOpen        UICmd = "swap-open"
	UICmdSwapRefresh     UICmd = "swap-refresh"
	UICmdSwapClose       UICmd = "swap-close"
	UICmdSwapRecovery    UICmd = "swap-recovery-plan"
	UICmdSettingsRefresh UICmd = "settings-refresh"
	UICmdActivityRefresh UICmd = "activity-refresh"
	UICmdActivityClear   UICmd = "activity-clear"

	UICmdConfirmOK     UICmd = "confirm-ok"
	UICmdConfirmCancel UICmd = "confirm-cancel"
)

// The prefixes a data-driven control may carry. The suffix is an id or an action name
// this page itself wrote into the document.
const (
	cmdViewPrefix        = "view-"
	cmdSwapAction        = "swap-action:"
	cmdMarketTake        = "market-take:"
	cmdMarketCancel      = "market-cancel:"
	cmdMarketAcceptTake  = "market-accept-take:"
	cmdMarketAcceptMatch = "market-accept-match:"
	cmdMarketAcceptOffer = "market-accept-reverse-offer:"
	cmdMarketIgnoreMatch = "market-ignore-match:"
	cmdWalletCreate      = "wallet-create:"
	cmdWalletCopy        = "wallet-copy:"
	cmdMarketTakes       = "market-takes:"
	cmdOpenSwap          = "open-swap:"
	cmdCoordSend         = "coord-send:"
	cmdCoordReceive      = "coord-receive:"
)

// The element ids are part of the page contract: index.html renders them and the
// headless check in scripts/verify-browser.py reads them.
const (
	ElementPageStatus      = "page-status"
	ElementWorkerStatus    = "worker-status"
	ElementHello           = "hello"
	ElementRoundTrip       = "round-trip"
	ElementVault           = "vault"
	ElementVaultBackup     = "vault-backup-out"
	ElementChainBackup     = "chain-backup-out"
	ElementHeadFork        = "head-fork-out"
	ElementVaultTest       = "vaulttest"
	ElementVaultChip       = "vault-chip"
	ElementVaultDeleteWarn = "vault-delete-warn"
	ElementIdentity        = "identity"
	ElementProxy           = "proxy"
	ElementEngine          = "engine"
	ElementMarket          = "market"
	ElementCoord           = "coord"
	ElementWallets         = "wallets"
	ElementWalletSlots     = "wallet-slots"
	ElementWalletCards     = "wallet-cards"
	ElementWalletCardEmpty = "wallet-cards-empty"
	// The per-chain address, balance and copy control are built by renderWalletCards,
	// not by index.html, so their ids are the suffix an id is made from: the swap view's
	// card for "btc" carries wallet-address-btc and wallet-balance-btc.
	ElementWalletAddress   = "wallet-address-"
	ElementWalletBalance   = "wallet-balance-"
	ElementWalletCopy      = "wallet-copy-"
	ElementWalletSlotEmpty = "wallet-slots-empty"
	ElementWalletAction    = "wallets-action-out"
	ElementActivityRows    = "activity-rows"
	ElementActivityEmpty   = "activity-empty"
	ElementActivityOut     = "activity-out"
	ElementEngineStatus    = "engine-status-out"
	ElementMarketRelays    = "market-relays-out"
	ElementAlert           = "alert"
	ElementAlertCommand    = "alert-command"
	ElementAlertText       = "alert-text"
	ElementBusy            = "busy-line"
	// The bottom bar is where housekeeping reports itself: a periodic read must not take
	// the veil, so this is the only thing it is allowed to change on screen.
	ElementStatusBar    = "status-bar"
	ElementStatusText   = "status-bar-text"
	ElementStatusDetail = "status-bar-detail"
	ElementWorking      = "working"
	ElementWorkingText  = "working-text"

	ElementIdentityOnce  = "identity-secret-once"
	ElementIdentityValue = "identity-secret-value"

	ElementDashboardHeights    = "dashboard-heights"
	ElementDashboardUnsolvable = "dashboard-unsolvable"
	ElementListActive          = "list-active"
	ElementListAttention       = "list-attention"
	ElementListSettled         = "list-settled"
	ElementListArchived        = "list-archived"
	ElementEngineNewOut        = "engine-new-out"
	ElementHeadOut             = "head-out"
	ElementHeadSeedReveal      = "head-seed-reveal"
	ElementHeadSeedWords       = "head-seed-words"
	ElementHeadHideSeed        = "head-hide-seed"

	ElementSwapTitle     = "swap-title"
	ElementSwapState     = "swap-state-badge"
	ElementSwapRole      = "swap-role"
	ElementSwapNext      = "swap-next"
	ElementSwapTerms     = "swap-terms"
	ElementSwapChains    = "swap-chains"
	ElementSwapReason    = "swap-reason"
	ElementSwapTimeline  = "swap-timeline"
	ElementSwapTxs       = "swap-txs"
	ElementSwapActions   = "swap-actions"
	ElementSwapActionOut = "swap-action-out"
	ElementSwapRecovery  = "swap-recovery-out"

	ElementMarketRead       = "market-read"
	ElementMarketOpen       = "market-open-rows"
	ElementMarketMine       = "market-mine-rows"
	ElementMarketTakes      = "market-takes-rows"
	ElementMarketMatches    = "market-matches-rows"
	ElementMarketOpenEmpty  = "market-open-empty"
	ElementMarketMineEmpty  = "market-mine-empty"
	ElementMarketTakesEmpty = "market-takes-empty"
	ElementMarketMatchEmpty = "market-matches-empty"
	ElementSettings         = "settings-summary"
	ElementCoordModeOut     = "coord-mode-out"

	DialogConfirm = "confirm-dialog"
	DialogTitle   = "confirm-title"
	DialogBody    = "confirm-body"
)

// The inputs a command's arguments are read from.
const (
	InputIdentitySecret    = "identity-secret"
	InputConfirmPassphrase = "confirm-passphrase"
	InputImportFile        = "import-vault-file"
	InputChainFile         = "chain-import-file"
	InputProxyURL          = "proxy-url"
	InputSwapID            = "swap-id"
	InputPassphrase        = "passphrase"
	InputWalletBlake       = "wallet-blake"
	InputWalletBTC         = "wallet-btc"
	InputWalletBlakeWatch  = "wallet-blake-watch"
	InputWalletBTCWatch    = "wallet-btc-watch"

	InputHeadBTCPhrase   = "head-btc-phrase"
	InputHeadBlakePhrase = "head-blake-phrase"
	InputHeadBTCPeer     = "head-btc-peer"
	InputHeadBlakePeer   = "head-blake-peer"
	InputHeadNetwork     = "head-network"
	InputHeadHRP         = "head-hrp"
	InputHeadRelay       = "head-relay"
	SelectHeadBTCGateway = "head-btc-gateway"
	SelectHeadBlakeGW    = "head-blake-gateway"

	InputCoordBlake = "coord-blake"
	InputCoordSats  = "coord-sats"
	InputCoordPeer  = "coord-peer"
	InputCoordKind  = "coord-kind"
	InputCoordMode  = "coord-mode-setting"

	InputRelays          = "relays"
	InputMarketBlake     = "market-blake"
	InputMarketSats      = "market-sats"
	InputMarketMinute    = "market-minutes"
	InputMarketDirection = "market-direction"

	InputAcceptSwap  = "accept-swap-id"
	InputAcceptAlice = "accept-alice-pub"
	ElementAcceptOut = "engine-accept-out"

	InputNewBlake = "new-blake"
	InputNewSats  = "new-sats"
	InputNewPeer  = "new-peer"
)

// Document markers. A marker means the thing actually happened in this browser, which is
// the only reason to have one; the headless check asserts markers rather than prose.
const (
	VerifiedAttribute         = "data-hello-verified"
	VaultVerifiedAttribute    = "data-vault-verified"
	VaultOpenAttribute        = "data-vault-open"
	CoordVerifiedAttribute    = "data-coord-verified"
	IdentityVerifiedAttribute = "data-identity-set"
	ProxyVerifiedAttribute    = "data-proxy-set"
	EngineVerifiedAttribute   = "data-engine-verified"
	MarketVerifiedAttribute   = "data-market-verified"

	// The client's own markers.
	BusyAttribute       = "data-busy"
	ActivityCountAttr   = "data-activity-count"
	ActivityEmptyAttr   = "data-activity-empty"
	ActivityEntryAttr   = "data-activity-entry"
	ActivityCommandAttr = "data-activity-command"
	ActivityOKAttr      = "data-activity-ok"
	ViewAttribute       = "data-view"
	SwapStateAttr       = "data-swap-state"
	NextActionAttr      = "data-next-action"
	MarketCountAttr     = "data-market-count"
	LastErrorAttr       = "data-last-error"
)

// actionSpec is one act the UI may perform, and what the confirmation says about it.
//
// The page does not decide whether an action is allowed — reconcile does — but it does
// decide what the person is told before it runs, and that is the difference between a
// button and a trap.
type actionSpec struct {
	// command is the worker command.
	command string
	// label is the button and dialog title.
	label string
	// what says what will happen, in one sentence.
	what string
	// economic marks an action that moves money, which always needs a second gesture.
	economic bool
	// swaps says the command acts on the selected swap.
	selected bool
}

// swapActions is every action the detail view can offer, keyed by the name its button
// carries.
var swapActions = map[string]actionSpec{
	"publish-offer":         {"engine.publish-offer", "Publish offer", "Publish the signed offer so the counterparty can accept it.", false, true},
	"receive-accept":        {"engine.receive-accept", "Receive acceptance", "Read the counterparty's signed acceptance and pin their keys.", false, true},
	"fund-blake":            {"engine.fund-blake", "Fund BLAKE", "Build, sign and broadcast the BLAKE HTLC funding transaction.", true, true},
	"fund-btc":              {"engine.fund-btc", "Fund BTC", "Build, sign and broadcast the Bitcoin HTLC funding transaction.", true, true},
	"verify-blake":          {"engine.verify-blake", "Verify BLAKE funding", "Prove the BLAKE HTLC on chain matches this swap's terms.", false, true},
	"verify-btc":            {"engine.verify-btc", "Verify BTC funding", "Prove the Bitcoin HTLC on chain matches this swap's terms.", false, true},
	"claim-btc":             {"engine.claim-btc", "Claim BTC", "Spend Bitcoin with the secret. This reveals the secret on Bitcoin.", true, true},
	"claim-blake":           {"engine.claim-blake", "Claim BLAKE", "Spend BLAKE with the revealed secret.", true, true},
	"refund-btc":            {"engine.refund-btc", "Refund BTC", "Spend Bitcoin's timelock branch after it matures.", true, true},
	"refund-blake":          {"engine.refund-blake", "Refund BLAKE", "Spend BLAKE's timelock branch after it matures.", true, true},
	"extract-secret":        {"engine.extract-secret", "Extract secret", "Read the preimage out of the Bitcoin claim into the sealed record.", false, true},
	"complete":              {"engine.complete", "Complete", "Close the swap once the BLAKE claim is confirmed and still active.", false, true},
	"sync-funding":          {"engine.sync-funding", "Sync funding", "Recover funding state from confirmed chain history.", false, true},
	"sync-settlement":       {"engine.sync-settlement", "Sync settlement", "Recover settlement state from confirmed chain history.", false, true},
	"resume":                {"engine.resume", "Resume", "Do the one action the reconciliation recommends.", true, true},
	"watch-htlc":            {"engine.watch-htlc", "Watch HTLC", "Import the HTLC descriptor into the watch-only wallet.", false, true},
	"refresh-timeouts":      {"engine.refresh-timeouts", "Refresh timeouts", "Recompute the deadlines of an unaccepted offer.", false, true},
	"publish-blake-funded":  {"engine.publish-blake-funded", "Announce BLAKE funded", "Publish the signed BLAKE funding announcement.", false, true},
	"receive-blake-funded":  {"engine.receive-blake-funded", "Receive BLAKE funded", "Read and apply the BLAKE funding announcement.", false, true},
	"publish-btc-funded":    {"engine.publish-btc-funded", "Announce BTC funded", "Publish the signed Bitcoin funding announcement.", false, true},
	"receive-btc-funded":    {"engine.receive-btc-funded", "Receive BTC funded", "Read and apply the Bitcoin funding announcement.", false, true},
	"publish-btc-claimed":   {"engine.publish-btc-claimed", "Announce BTC claimed", "Publish the signed Bitcoin claim announcement.", false, true},
	"receive-btc-claimed":   {"engine.receive-btc-claimed", "Receive BTC claimed", "Read and apply the Bitcoin claim announcement.", false, true},
	"publish-blake-claimed": {"engine.publish-blake-claimed", "Announce BLAKE claimed", "Publish the signed BLAKE claim announcement.", false, true},
	"receive-blake-claimed": {"engine.receive-blake-claimed", "Receive BLAKE claimed", "Read and apply the BLAKE claim announcement.", false, true},
	"publish-btc-refunded":  {"engine.publish-btc-refunded", "Announce BTC refunded", "Publish the signed Bitcoin refund announcement.", false, true},
	"receive-btc-refunded":  {"engine.receive-btc-refunded", "Receive BTC refunded", "Read and apply the Bitcoin refund announcement.", false, true},
}

// nextActionButton is the action reconcile recommends for each of its actions.
//
// It exists so the detail view has one obvious primary button, and so a person who has
// never read the protocol can do the safe thing without choosing. The action still comes
// from reconcile; this only names the button that performs it.
var nextActionButton = map[string]string{
	"publish-offer":    "publish-offer",
	"receive-accept":   "receive-accept",
	"fund-blake":       "fund-blake",
	"fund-btc":         "fund-btc",
	"claim-btc":        "claim-btc",
	"claim-blake":      "claim-blake",
	"refund-btc":       "refund-btc",
	"refund-blake":     "refund-blake",
	"complete":         "complete",
	"sync-funding":     "sync-funding",
	"sync-settlement":  "sync-settlement",
	"watch-htlc":       "watch-htlc",
	"refresh-timeouts": "refresh-timeouts",
}

// app is the page's whole state.
//
// It is one value owned by the domain loop and passed by pointer to the renderers. There
// is no package-level state: a second domain in the same instance (a test, a future split)
// must not see this one's.
type app struct {
	// view is the visible section.
	view string
	// selected is the swap the detail view is showing.
	selected string
	// dashboard and market are the last snapshots.
	dashboard proto.DashboardView
	market    proto.MarketView
	// summary is the last reconcile of the selected swap.
	summary proto.SwapSummary
	// haveSummary reports that summary describes something.
	haveSummary bool
	// pending is the action the dialog is asking about.
	pending *pendingAction
	// focusBeforeDialog is the element id focus returns to.
	focusBeforeDialog string
	// inflight is the sequence number of the command in flight, zero when idle.
	inflight uint32
	// busyCommand names the command holding the one-at-a-time slot, so a tap that
	// arrives while it runs can say what it is waiting for.
	busyCommand string
	// pendingPress is a press that arrived while a background read was in flight.
	pendingPress string
	// headAttempts bounds the automatic retries after a gateway rotation.
	headAttempts int
	// statusGen invalidates a late bar timer when a newer command has taken the bar.
	statusGen uint32
	// busy reports whether a command is in flight.
	busy bool
	// lastError is the last refusal, shown inline until dismissed.
	lastError string
	// unlocked mirrors the vault's state, so the page can start its own sequence.
	unlocked bool
	// identity is the public key, empty when none is configured.
	identity string
	// restore is the swap id read back from the sealed selection.
	restore string
	// commandLog is the last commands this page sent, for diagnosis.
	commandLog []string
	// ticker drives the light dashboard refresh; tick is its channel, nil when off.
	ticker *time.Ticker
	tick   <-chan time.Time
	// marketOfferID is the offer whose takes are on screen, so an acceptance can name it.
	marketOfferID string
	// relays, proxy and walletNames are the configuration the Settings view shows.
	relays      []string
	proxy       string
	walletNames map[string]string
	// walletSlots is the four rows the Settings view shows, with the node's answer about
	// each. It comes from wallets.status, so the page never guesses which wallet exists.
	link        *tinyspawn.Duplex[proto.Envelope]
	seq         *uint32
	refresh     *queue
	walletSlots []proto.WalletSlotView
	// slotsSignature is what the wallet rows were last built from, so an unchanged
	// periodic read does not rebuild them.
	slotsSignature string
	// activity is the last page of the sealed log.
	activity proto.ActivityView
	// headForkable is the last list of shared pre-fork coins the split card showed.
	headForkable []proto.HeadForkCoin
}

// pendingAction is one act waiting for its second gesture.
type pendingAction struct {
	spec    actionSpec
	request proto.Request
	swapID  string
	// detail is what the confirmation shows, beyond the spec's sentence.
	detail [][2]string
	// prompt names the extra controls the dialog shows. An empty prompt is the ordinary
	// yes or no.
	prompt string
}

// The prompts a confirmation can add to its body. They are strings rather than values
// because the dialog is built by the renderer from this marker.
const (
	// promptImportFile asks for the backup's own passphrase and the file it belongs to.
	promptImportFile = "import-file"
	// promptChainFile asks for the chain snapshot a restore applies.
	promptChainFile = "chain-file"
)

// Domain is the page's event loop. It runs until Stop is closed.
func Domain(_ struct{}, ch Chans) {
	defer setPageStatus("stopped", "bad")

	state := &app{view: ViewSetup}

	seq := uint32(0)

	sendHello := func() {
		seq++

		ch.Link.Send(proto.Envelope{
			Kind: proto.Hello,
			Seq:  seq,
			Body: "hello from the page",
			AtMS: time.Now().UnixMilli(),
		})
	}

	setPageStatus("waiting for the worker", "wait")
	setView(state, ViewSetup)
	sendHello()

	// refresh is the sequence the page runs after unlocking: the configuration, the
	// chains, the market and the dashboard. One at a time, because the worker runs one
	// command per message.
	refresh := newQueue()

	// The result handlers run without the loop's link, and some results imply a follow-up:
	// a saved head is what starts its own connect. These are the loop's own handles.
	state.link = &ch.Link
	state.seq = &seq
	state.refresh = refresh

	for {
		select {
		case e := <-ch.Link.Recv():
			switch e.Kind {
			case proto.WorkerReady:
				markWorkerReady()
				setWorkerStatus("connected", "wait")

			case proto.HelloAck:
				renderAck(e)

			case proto.Progress:
				//
				// The veil is for work a press is waiting on. Progress with no command in
				// flight is the head's own background service reporting a chain advance,
				// which is exactly the case that must never cover the page: nothing was
				// pressed, so there is nothing to wait for.
				//
				if !state.busy || backgroundCommand(state.busyCommand) {
					statusProgress(state, e.Body)

					continue
				}

				// A running command saying where it is. It replaces the veil text and
				// nothing else: the command is still in flight, so the one-at-a-time rule
				// still holds and the answer still arrives as a CommandResult.
				setBusy(state, e.Body)

			case proto.CommandResult:
				finishCommand(state, ch.Link, &seq, e, refresh)

			default:
				consoleLog("page: ignoring unexpected kind " + string(e.Kind))
			}

		case cmd := <-ch.UI:
			handleUI(state, ch.Link, &seq, cmd, refresh)

		case <-state.tick:
			//
			// A light refresh while a swap view is open. It is a read, so it is queued
			// behind whatever the operator is doing rather than interrupting it.
			//
			queueCommand(refresh, state, ch.Link, &seq, proto.Request{Command: "engine.dashboard"})

		case <-ch.Stop.Done():
			return
		}
	}
}

// handleUI turns one control's command into work.
//
// It is the page's only dispatcher: navigation changes the view, everything else becomes a
// worker request, and the actions that move money are held until the dialog confirms them.
func handleUI(state *app, link tinyspawn.Duplex[proto.Envelope], seq *uint32, cmd string, refresh *queue) {
	cmd = strings.TrimSpace(cmd)

	if cmd == "" {
		return
	}

	// The dialog's own two buttons are answered whatever the busy state: a cancel must
	// always work.
	switch cmd {
	case UICmdConfirmCancel:
		cancelConfirmation(state)

		return

	case UICmdConfirmOK:
		confirmPending(state, link, seq, refresh)

		return

	case UICmdDismissError:
		clearError(state)

		return
	}

	//
	// One command at a time. A second tap while one is in flight is not queued: the
	// operator asked twice for the same thing, and doing it twice is worse than doing it
	// once.
	//
	// But it must not be dropped silently either. A tap an operator made and the page
	// discarded is the page lying about what it did, and it is exactly what made "press
	// Generate identity and nothing happens" look like a worker failure. The busy line
	// names what is in flight and says the tap was not run, so the next tap is informed.
	//
	//
	// The escape hatch is the one command that is allowed through while busy: its whole
	// purpose is to end a command that is still in flight and never answered, so
	// refusing it because a command is in flight is refusing it exactly when it is
	// needed. It is also what the automatic timeout calls.
	if state.busy {
		//
		// A background read in flight is not a reason to swallow a press. The veil used to
		// make this unreachable, but housekeeping no longer raises one, so a press that
		// arrives during a sync is the operator's real intent and is held until the sync
		// finishes rather than dropped.
		//
		if backgroundCommand(state.busyCommand) {
			state.pendingPress = cmd
			consoleLog("page: holding " + cmd + " until " + state.busyCommand + " finishes")

			return
		}

		consoleLog("page: ignoring " + cmd + " while another command is in flight")

		return
	}

	if cmd == UICmdDismissBusy {
		state.busy = false
		state.inflight = 0
		state.busyCommand = ""
		clearBusy(state)
		showError(state, "", "the page stopped waiting for an answer; press the action again")

		return
	}

	if cmd == UICmdSwapClose {
		setView(state, ViewSwaps)
		queueCommand(refresh, state, link, seq, proto.Request{Command: "engine.dashboard"})

		return
	}

	if strings.HasPrefix(cmd, cmdViewPrefix) {
		setView(state, strings.TrimPrefix(cmd, cmdViewPrefix))
		afterView(state, link, seq, refresh)

		return
	}

	if cmd == UICmdPing {
		//
		// A ping is answered by the worker's greeting, not by a command result, so it must
		// not take the single in-flight slot: it would sit there until the stuck watcher
		// gave up, and every command queued behind it would wait with it.
		//
		beginBackground(state, "ping")

		seq0 := *seq + 1
		*seq = seq0

		link.Send(proto.Envelope{
			Kind: proto.Hello, Seq: seq0, Body: "hello from the page",
			AtMS: time.Now().UnixMilli(),
		})

		return
	}

	if cmd == UICmdVaultTest {
		startCommand(state, link, seq, proto.Request{Command: "vault.selftest"})

		return
	}

	//
	// The diagnostics panel sends coord-send / coord-receive and names the message type in a
	// field, because that is the form a hand-driven handshake takes. The swap view sends the
	// same commands with the type in the command, because its buttons are made from the
	// record's own message list.
	//
	if cmd == UICmdCoordSend || cmd == UICmdCoordReceive {
		kind := strings.ToLower(strings.TrimSpace(inputValue(InputCoordKind)))

		direction := "send"

		if cmd == UICmdCoordReceive {
			direction = "receive"
		}

		beginCoord(state, kind, direction)

		return
	}

	// A swap action from the detail view: look it up, then ask for confirmation.
	if name, found := strings.CutPrefix(cmd, cmdSwapAction); found {
		beginSwapAction(state, name)

		return
	}

	if cmd == UICmdSwapOpen {
		openSwap(state, link, seq, strings.TrimSpace(inputValue(InputSwapID)), refresh)

		return
	}

	if swapID, found := strings.CutPrefix(cmd, cmdOpenSwap); found {
		openSwap(state, link, seq, swapID, refresh)

		return
	}

	if offerID, found := strings.CutPrefix(cmd, cmdMarketTakes); found {
		state.marketOfferID = offerID

		startCommand(state, link, seq, proto.Request{
			Command: "market.takes",
			Args:    map[string]string{"offer_id": offerID},
		})

		return
	}

	if offerID, found := strings.CutPrefix(cmd, cmdMarketTake); found {
		beginMarketTake(state, offerID)

		return
	}

	if offerID, found := strings.CutPrefix(cmd, cmdMarketCancel); found {
		beginMarketCancel(state, offerID)

		return
	}

	if takeID, found := strings.CutPrefix(cmd, cmdMarketAcceptTake); found {
		beginMarketAcceptTake(state, takeID)

		return
	}

	if matchID, found := strings.CutPrefix(cmd, cmdMarketAcceptMatch); found {
		beginMarketAcceptMatch(state, matchID)

		return
	}

	if matchID, found := strings.CutPrefix(cmd, cmdMarketAcceptOffer); found {
		beginMarketAcceptReverseOffer(state, matchID)

		return
	}

	if matchID, found := strings.CutPrefix(cmd, cmdMarketIgnoreMatch); found {
		beginMarketIgnoreMatch(state, matchID)

		return
	}

	if slot, found := strings.CutPrefix(cmd, cmdWalletCreate); found {
		beginWalletCreate(state, slot)

		return
	}

	if cmd == UICmdActivityClear {
		beginActivityClear(state)

		return
	}

	if cmd == UICmdVaultExport {
		beginVaultExport(state)

		return
	}

	if cmd == UICmdVaultImport {
		beginVaultImport(state)

		return
	}

	if cmd == UICmdChainBackupBTC {
		beginChainBackup(state, "btc")

		return
	}

	if cmd == UICmdChainBackupBlake {
		beginChainBackup(state, "blake")

		return
	}

	if cmd == UICmdChainRestore {
		beginChainRestore(state)

		return
	}

	if cmd == UICmdHeadFork {
		beginHeadFork(state)

		return
	}

	if cmd == UICmdEngineAccept {
		beginAcceptOffer(state)

		return
	}

	if cmd == UICmdMarketPublish {
		beginMarketPublish(state)

		return
	}

	if kind, found := strings.CutPrefix(cmd, cmdCoordSend); found {
		beginCoord(state, kind, "send")

		return
	}

	if kind, found := strings.CutPrefix(cmd, cmdCoordReceive); found {
		beginCoord(state, kind, "receive")

		return
	}

	if slot, found := strings.CutPrefix(cmd, cmdWalletCopy); found {
		copyWalletAddress(slot)

		return
	}

	if request, ok := uiRequest(state, cmd); ok {
		startCommand(state, link, seq, request)

		return
	}

	consoleLog("page: ignoring unknown UI command " + cmd)
}

// afterView runs the reads a view needs when it opens.
func afterView(state *app, link tinyspawn.Duplex[proto.Envelope], seq *uint32, refresh *queue) {
	switch state.view {
	case ViewSwaps:
		queueCommand(refresh, state, link, seq, proto.Request{Command: "engine.dashboard"})

	case ViewMarket:
		queueCommand(refresh, state, link, seq, proto.Request{Command: "market.list"})

	case ViewSettings:
		queueCommand(refresh, state, link, seq, proto.Request{Command: "wallets.status"})

	case ViewActivity:
		queueCommand(refresh, state, link, seq, proto.Request{Command: "activity.list"})
	}
}

// bootstrap is the sequence the page runs once the vault is open.
//
// The origin is offered first, so an app served by the app server needs no proxy setting;
// then the configuration, the chains, the market and the dashboard. Each is one command,
// and the queue sends them one at a time.
func bootstrap(state *app, link tinyspawn.Duplex[proto.Envelope], seq *uint32, refresh *queue) {
	//
	// On a rig the page and the relay are the same origin: torly serves the static files
	// and the websocket on one port. The relay field's default is the public relay, which is
	// right for the deployed app and wrong here, and a wrong default silently points a local
	// head at mainnet gateways. It is filled from the origin the page was loaded from, so
	// the field says where the page actually is.
	//
	if relay := pageRelay(); relay != "" && inputValue(InputHeadRelay) == defaultHeadRelay {
		setInputValue(InputHeadRelay, relay)
	}

	if origin := documentOrigin(); origin != "" {
		queueCommand(refresh, state, link, seq, proto.Request{
			Command: "proxy.default",
			Args:    map[string]string{"url": origin},
		})
	}

	//
	// What is read after an unlock is chosen by what the page shows, not by what exists.
	//
	// The four facts in the header - vault, identity, proxy, head - are read always. The
	// engine is only read when a swap is open, because on a deployment with no node those
	// reads fail, and a failing read that nobody asked for is a red line and a wasted
	// round trip. The market is read when the market is open.
	//
	//
	// The wallet read is decided by head.saved, not queued blindly beside it: a saved head
	// is built by head.sync, and sending wallets.status as well would start the same chain
	// verification twice and pay for the slower of the two.
	//
	read := []proto.Request{
		{Command: "identity.status"},
		{Command: "proxy.status"},
		{Command: "head.saved"},
		{Command: "ui.get"},
	}

	if state.selected != "" {
		read = append(read,
			proto.Request{Command: "engine.status"},
			proto.Request{Command: "engine.dashboard"},
		)
	}

	if state.view == ViewMarket {
		read = append(read, proto.Request{Command: "market.relays"})
	}

	for _, request := range read {
		queueCommand(refresh, state, link, seq, request)
	}
}

// uiRequest maps a simple control to its worker request.
//
// Arguments are read from the document at send time, so a value the person just typed
// cannot be stale in a closure.
func uiRequest(state *app, cmd UICmd) (proto.Request, bool) {
	switch cmd {
	case UICmdVaultCreate:
		return proto.Request{
			Command: "vault.create",
			Args:    map[string]string{"passphrase": inputValue(InputPassphrase)},
		}, true

	case UICmdVaultReset:
		// The warning, not the delete. Nothing is sent until the second press.
		elementHidden(ElementVaultDeleteWarn, false)

		return proto.Request{}, false

	case UICmdVaultDeleteCancel:
		elementHidden(ElementVaultDeleteWarn, true)

		return proto.Request{}, false

	case UICmdVaultDeleteConfirm:
		return proto.Request{
			Command: "vault.reset",
			Args:    map[string]string{"confirm": "delete"},
		}, true

	case UICmdVaultUnlock:
		return proto.Request{
			Command: "vault.unlock",
			Args:    map[string]string{"passphrase": inputValue(InputPassphrase)},
		}, true

	case UICmdVaultLock:
		return proto.Request{Command: "vault.lock"}, true

	case UICmdIdentityStatus:
		return proto.Request{Command: "identity.status"}, true

	case UICmdIdentitySet:
		return proto.Request{
			Command: "identity.set",
			Args:    map[string]string{"secret": inputValue(InputIdentitySecret)},
		}, true

	case UICmdIdentityGenerate:
		return proto.Request{Command: "identity.generate"}, true

	case UICmdProxyStatus:
		return proto.Request{Command: "proxy.status"}, true

	case UICmdProxySet:
		return proto.Request{
			Command: "proxy.set",
			Args:    map[string]string{"url": proxyInput()},
		}, true

	case UICmdWalletsStatus:
		return proto.Request{Command: "wallets.status"}, true

	case UICmdHeadNewSeed:
		return proto.Request{Command: "head.new-seed"}, true

	case UICmdHeadForkable:
		return proto.Request{Command: "head.forkable"}, true

	case UICmdHeadSaved:
		return proto.Request{Command: "head.saved"}, true

	case UICmdHeadSync:
		return proto.Request{Command: "head.sync"}, true

	case UICmdHeadConfigure:
		//
		// A gateway chosen in the selector is a peer: it names exactly the back
		// end the operator picked, so the worker dials it rather than running
		// discovery again and possibly choosing differently. The pinned peer
		// field wins over the selector when both are set, because a typed URI
		// is the more deliberate statement.
		//
		btcPeer := inputValue(InputHeadBTCPeer)
		if btcPeer == "" {
			btcPeer = chosenOption(SelectHeadBTCGateway)
		}

		blakePeer := inputValue(InputHeadBlakePeer)
		if blakePeer == "" {
			blakePeer = chosenOption(SelectHeadBlakeGW)
		}

		return proto.Request{
			Command: "head.configure",
			Args: map[string]string{
				"btc_phrase":   inputValue(InputHeadBTCPhrase),
				"blake_phrase": inputValue(InputHeadBlakePhrase),
				"btc_peer":     btcPeer,
				"blake_peer":   blakePeer,
				"relay":        inputValue(InputHeadRelay),
				"network":      inputValue(InputHeadNetwork),
				"hrp":          inputValue(InputHeadHRP),
			},
		}, true

	case UICmdHeadRevealSeed:
		// The warning first, the words on a second press. Showing a seed on one click is
		// how a shoulder, a stream or a screenshot takes a wallet.
		elementHidden(ElementHeadSeedReveal, false)
		elementHidden(ElementHeadSeedWords, false)
		clearText(ElementHeadSeedWords)
		elementHidden(ElementHeadHideSeed, false)

		return proto.Request{}, false

	case UICmdHeadHideSeed:
		clearText(ElementHeadSeedWords)
		elementHidden(ElementHeadSeedReveal, true)
		elementHidden(ElementHeadHideSeed, true)

		return proto.Request{}, false

	case UICmdHeadConfirmReveal:
		return proto.Request{Command: "head.reveal-seed"}, true

	case UICmdHeadChainReset:
		return proto.Request{Command: "head.chain-reset"}, true

	case UICmdHeadDiscover:
		return proto.Request{
			Command: "head.discover",
			Args: map[string]string{
				"relay": inputValue(InputHeadRelay),
				"json":  "1",
			},
		}, true

	case UICmdWalletsSet:
		return proto.Request{
			Command: "wallets.set",
			Args: map[string]string{
				"blake":       inputValue(InputWalletBlake),
				"btc":         inputValue(InputWalletBTC),
				"blake_watch": inputValue(InputWalletBlakeWatch),
				"btc_watch":   inputValue(InputWalletBTCWatch),
			},
		}, true

	case UICmdEngineStatus:
		return proto.Request{Command: "engine.status"}, true

	case UICmdEngineList:
		return proto.Request{Command: "engine.list"}, true

	case UICmdEngineShow:
		return proto.Request{
			Command: "engine.show", Args: map[string]string{"swap_id": inputValue(InputSwapID)},
		}, true

	case UICmdEngineReconcile:
		return proto.Request{
			Command: "engine.reconcile", Args: map[string]string{"swap_id": inputValue(InputSwapID)},
		}, true

	case UICmdEngineNext:
		return proto.Request{
			Command: "engine.next", Args: map[string]string{"swap_id": inputValue(InputSwapID)},
		}, true

	case UICmdEngineDashboard:
		return proto.Request{Command: "engine.dashboard"}, true

	case UICmdEngineResumeAll:
		return proto.Request{Command: "engine.resume-all"}, true

	case UICmdEngineNew:
		return proto.Request{
			Command: "engine.new",
			Args: map[string]string{
				"blake": inputValue(InputNewBlake),
				"sats":  inputValue(InputNewSats),
				"peer":  inputValue(InputNewPeer),
			},
		}, true

	case UICmdMarketRelays:
		return proto.Request{Command: "market.relays"}, true

	case UICmdMarketSetRelays:
		return proto.Request{
			Command: "market.set-relays",
			Args:    map[string]string{"relays": inputValue(InputRelays)},
		}, true

	case UICmdMarketList:
		return proto.Request{Command: "market.list"}, true

	case UICmdMarketMatches:
		// The matches of a negotiation are published by the maker, so the other side has to
		// ask for them; the page refreshes automatically after its own actions, and this is
		// the button for everything a peer did.
		return proto.Request{Command: "market.matches"}, true

	case UICmdCoordMode:
		return proto.Request{Command: "coord.mode"}, true

	case UICmdCoordSetMode:
		return proto.Request{
			Command: "coord.set-mode",
			Args:    map[string]string{"mode": inputValue(InputCoordMode)},
		}, true

	case UICmdCoordOpen:
		return proto.Request{
			Command: "coord.open",
			Args: map[string]string{
				"blake":         inputValue(InputCoordBlake),
				"sats":          inputValue(InputCoordSats),
				"nostr_bob_pub": inputValue(InputCoordPeer),
			},
		}, true

	case UICmdActivityRefresh:
		return proto.Request{Command: "activity.list"}, true

	case UICmdActivityClear:
		return proto.Request{
			Command: "activity.clear",
			Args:    map[string]string{"confirm": "clear"},
		}, true

	case UICmdSwapRefresh, UICmdSettingsRefresh:
		if state.selected != "" {
			return proto.Request{
				Command: "engine.reconcile",
				Args:    map[string]string{"swap_id": state.selected},
			}, true
		}

		return proto.Request{Command: "engine.dashboard"}, true

	case UICmdSwapClose:
		return proto.Request{Command: "engine.dashboard"}, true

	case UICmdSwapRecovery:
		return proto.Request{
			Command: "engine.recovery-plan",
			Args:    map[string]string{"swap_id": state.selected},
		}, true
	}

	return proto.Request{}, false
}

// startCommand sends one request and marks the page busy.
func startCommand(state *app, link tinyspawn.Duplex[proto.Envelope], seq *uint32, request proto.Request) {
	body, err := proto.EncodeRequest(request)

	if err != nil {
		showError(state, request.Command, "could not encode the request: "+err.Error())

		return
	}

	*seq = *seq + 1

	state.busy = true
	state.inflight = *seq

	//
	// Two kinds of command, two places to show them. Work the operator pressed for holds
	// the page; housekeeping is reported in the bottom bar and blocks nothing, because a
	// periodic read has no answer anyone is waiting on.
	//
	if backgroundCommand(request.Command) {
		beginBackground(state, request.Command)
	} else {
		setBusy(state, "running "+request.Command)
	}

	state.busyCommand = request.Command
	jsSetBodyAttr("data-last-command", request.Command)
	jsSetBodyAttr("data-command", "busy")

	// A bounded log of what this page has sent, for a check that needs to know which
	// command produced a result. It carries command names, never arguments.
	state.commandLog = append(state.commandLog, request.Command)

	if len(state.commandLog) > 24 {
		state.commandLog = state.commandLog[len(state.commandLog)-24:]
	}

	jsSetBodyAttr("data-command-log", strings.Join(state.commandLog, ","))

	//
	// The count of commands actually sent is on the document so a check can prove that a
	// double click sent one command rather than two. It is incremented here, which is the
	// only place a command leaves the page.
	//
	jsSetBodyAttr("data-commands-sent", strconv.Itoa(commandsSent+1))
	commandsSent++

	link.Send(proto.Envelope{
		Kind: proto.Command,
		Seq:  *seq,
		Body: body,
		AtMS: time.Now().UnixMilli(),
	})
}

// commandsSent counts the commands this page has sent. It is the domain's own evidence that
// one tap is one command; it never changes a decision.
var commandsSent int

// finishCommand handles one result: the busy state clears, the view updates, and a
// refusal is shown verbatim.
func finishCommand(
	state *app, link tinyspawn.Duplex[proto.Envelope], seq *uint32,
	e proto.Envelope, refresh *queue,
) {
	result, err := proto.DecodeResult(e.Body)

	if err != nil {
		state.busy = false
		state.inflight = 0
		state.busyCommand = ""
		clearBusy(state)
		showError(state, "", "the result could not be decoded: "+err.Error())

		return
	}

	wasBackground := backgroundCommand(result.Command)

	state.busy = false
	state.inflight = 0
	state.busyCommand = ""
	jsSetBodyAttr("data-command", "idle")

	if wasBackground {
		// The bar, and only the bar: a periodic read that finished must not repaint the
		// veil or move anything the operator is looking at.
		endBackground(state, result.Command, result.OK, shorten(result.Text))

		// A press held while this read ran is now free to go, in the order it was made.
		if state.pendingPress != "" {
			held := state.pendingPress
			state.pendingPress = ""
			handleUI(state, link, seq, held, refresh)
		}
	} else {
		clearBusy(state)
	}

	if !result.OK {
		//
		// A refusal changes nothing, so nothing is refreshed. Refreshing after a failure
		// would be worse than wasted work: a failed read of a swap that does not exist would
		// queue another read of it, and the page would loop for as long as it stayed open.
		//
		// An automatic read that fails is a state, not an event: the page ran it, not the
		// operator, and a red bar that appears on its own every reload is noise the
		// operator has to dismiss. It is written to its own panel, where it stays and can
		// be read, and it does not raise the alert. A command the operator asked for still
		// raises it, because that is the one they are waiting on.
		//
		//
		// A failed head build is the one refusal the operator is waiting on: they pressed
		// Connect head and nothing happened. The reason belongs on the head panel, where
		// the button is, with the command name in front of it.
		//
		if !result.OK && strings.HasPrefix(result.Command, "head.") {
			//
			// A build that rotated the chain to another gateway has already described the
			// remedy, so the remedy is applied rather than printed: the retry is queued and
			// the operator is told which attempt this is. Bounded, because a relay with no
			// working gateway must end in a message, not a loop.
			//
			if result.Command == "head.sync" && state.headAttempts < 3 &&
				strings.Contains(result.Error, "switched this chain to the next gateway") {
				state.headAttempts++
				routeText(ElementHeadOut, "switched gateway; trying again ("+
					strconv.Itoa(state.headAttempts)+")", "warn")
				state.queueOn(proto.Request{Command: "head.sync"})

				return
			}

			routeText(ElementHeadOut, result.Command+": "+result.Error, "bad")
			showError(state, result.Command, result.Error)

			return
		}

		if !result.OK && isBackgroundState(result.Command, result.Error) {
			// A deployment with no chain data source is not an error the operator caused
			// or can dismiss; it is where the head panel says what to do.
			routeText(ElementHeadOut, result.Error, "warn")

			return
		}

		if isAutomaticRead(result.Command) {
			routeText(panelFor(result.Command), stateText(result.Command, result.Error), "warn")

			return
		}

		showError(state, result.Command, result.Error)
		routeText(panelFor(result.Command), "ERROR: "+result.Error, "bad")

		return
	}

	//
	// A refusal stays on screen until it is dismissed or the command is retried. The
	// refresh that follows every action must not wipe it: a check, and a person, need to
	// read the sentence the engine wrote, and the automatic read that succeeds a second
	// later says nothing about the action that failed.
	//
	if !isAutomaticRead(result.Command) {
		clearError(state)
	}

	applyResult(state, result)

	// Creating a swap opens it: the next thing an operator does is fund it, and making them
	// find it in a list first would be a step that exists only for the page's convenience.
	if (result.Command == "engine.new" || result.Command == "engine.accept-offer") &&
		state.selected != "" {
		setView(state, ViewSwap)

		queueSelection(state, link, seq, refresh)
	}

	// Configuring the head is the start of the work, not the answer: load the
	// two wallets it just opened so the swap view has cards to show.
	if result.Command == "head.configure" {
		setView(state, ViewSwap)

		queueCommand(refresh, state, link, seq, proto.Request{Command: "wallets.status"})
	}

	// A head that failed to build leaves the page where the button is, so the reason is
	// next to it. The Swap view is for a working head.
	if strings.HasPrefix(result.Command, "head.") && !result.OK {
		setView(state, ViewSetup)
	}

	// The swap the person last opened is restored after a reload, which is the one thing
	// that makes continuing after a reload easy.
	if result.Command == "ui.get" && state.restore != "" && state.selected == "" {
		state.selected = state.restore
		state.restore = ""

		setText(ElementSwapTitle, state.selected)

		queueCommand(refresh, state, link, seq, proto.Request{
			Command: "engine.reconcile",
			Args:    map[string]string{"swap_id": state.selected},
		})
	}

	if result.Command == "vault.unlock" || result.Command == "vault.create" {
		bootstrap(state, link, seq, refresh)
	}

	// The wallet rows are the node's answer, so they are re-read after anything that could
	// have changed one: a different name, or a wallet that did not exist a moment ago.
	if result.Command == "wallets.set" || result.Command == "wallets.create" {
		queueCommand(refresh, state, link, seq, proto.Request{Command: "wallets.status"})
	}

	// An identity is what makes the engine usable: without one, every chain read is refused
	// with "no participant identity". Setting or generating one therefore refreshes the
	// reads that depend on it, rather than leaving a page that says it cannot reach a chain.
	if result.Command == "identity.set" || result.Command == "identity.generate" {
		queueCommand(refresh, state, link, seq, proto.Request{Command: "identity.status"})
		queueCommand(refresh, state, link, seq, proto.Request{Command: "engine.status"})
		queueCommand(refresh, state, link, seq, proto.Request{Command: "wallets.status"})
	}

	// Every action refreshes what it changed: the selected swap's reconciliation and the
	// dashboard. It is one command at a time, so they are queued rather than sent at once.
	if isAction(result.Command) {
		refresh.selected(state, link, seq)
		queueCommand(refresh, state, link, seq, proto.Request{Command: "engine.dashboard"})
	}

	// A market act changes the book, the takes or the matches, so all of them are re-read:
	// a Market screen that did not show the offer it just advertised, or the take it just
	// accepted, would look like a failed command.
	switch result.Command {
	case "market.publish", "market.take", "market.cancel":
		queueCommand(refresh, state, link, seq, proto.Request{Command: "market.list"})

	case "market.accept-take", "market.accept-match", "market.accept-reverse-match",
		"market.accept-reverse-offer", "market.ignore-match":
		// The matches list changes on every one of these, and an ignore only changes the
		// matches: the book and this participant's own offers are untouched, so re-reading
		// them would be two reads for a fact that did not change.
		queueCommand(refresh, state, link, seq, proto.Request{Command: "market.matches"})

		if result.Command == "market.ignore-match" {
			break
		}

		queueCommand(refresh, state, link, seq, proto.Request{Command: "market.list"})
	}

	refresh.next(state, link, seq)
}

// queue is the page's own small command queue.
//
// It exists because the rule is one command in flight: a refresh after an action is two
// reads, and a page that sent both would have two results racing to describe the same
// swap.
type queue struct {
	pending []proto.Request
}

// newQueue returns an empty queue.
func newQueue() *queue { return &queue{} }

// queueCommand adds a request to the queue and starts it if nothing is running.
func queueCommand(q *queue, state *app, link tinyspawn.Duplex[proto.Envelope], seq *uint32, request proto.Request) {
	q.pending = append(q.pending, request)

	q.next(state, link, seq)
}

// next starts the next queued request, if the page is idle.
func (q *queue) next(state *app, link tinyspawn.Duplex[proto.Envelope], seq *uint32) {
	if state.busy {
		return
	}

	if len(q.pending) == 0 {
		return
	}

	request := q.pending[0]
	q.pending = q.pending[1:]

	startCommand(state, link, seq, request)
}

// selected queues a reconcile of the selected swap, when there is one.
func (q *queue) selected(state *app, link tinyspawn.Duplex[proto.Envelope], seq *uint32) {
	if state.selected == "" {
		return
	}

	queueCommand(q, state, link, seq, proto.Request{
		Command: "engine.reconcile",
		Args:    map[string]string{"swap_id": state.selected},
	})
}

// isAutomaticRead reports whether a command is one the page runs by itself.
func isAutomaticRead(command string) bool {
	switch command {
	case "engine.status", "engine.list", "engine.show", "engine.reconcile",
		"engine.next", "engine.dashboard", "wallets.status", "identity.status",
		"proxy.status", "market.list", "market.relays", "ui.get", "activity.list":
		return true
	}

	return false
}

// isAction reports whether a command changed something, which is what decides whether the
// page refreshes afterwards.
func isAction(command string) bool {
	switch command {
	case "engine.status", "engine.list", "engine.show", "engine.reconcile",
		"engine.next", "engine.dashboard", "engine.recovery-plan", "wallets.status",
		"vault.status", "vault.selftest", "identity.status", "proxy.status",
		"market.list", "market.relays", "market.set-relays", "coord.mode", "ui.get", "ui.set",
		"activity.list":
		return false
	}

	return strings.HasPrefix(command, "engine.") || strings.HasPrefix(command, "market.")
}

// queueSelection records the opened swap in the sealed vault.
func queueSelection(state *app, link tinyspawn.Duplex[proto.Envelope], seq *uint32, refresh *queue) {
	if state.selected == "" {
		return
	}

	queueCommand(refresh, state, link, seq, proto.Request{
		Command: "ui.set",
		Args:    map[string]string{"selected": state.selected},
	})
}

// applyResult routes a successful result to the view it belongs to.
func applyResult(state *app, result proto.Result) {
	applyMarker(result.Command)

	switch result.Command {
	case "vault.selftest":
		routeText(ElementVaultTest, result.Text, "ok")
		mark(VaultVerifiedAttribute)

	case "ui.get":
		state.restore = strings.TrimSpace(strings.TrimPrefix(result.Text, "selected:"))

	case "ui.set":
		// A selection that could not be stored is not a reason to stop working; it is a
		// convenience, and the swap itself is in the vault already.

	case "vault.status", "vault.crypto":
		routeText(ElementVault, result.Text, "ok")

	case "vault.export":
		applyVaultExport(state, result)

	case "vault.import":
		applyVaultImport(state, result)

	case "chain.backup":
		applyChainBackup(state, result)

	case "chain.restore":
		applyChainRestore(state, result)

	case "head.forkable":
		applyHeadForkable(state, result)

	case "head.fork":
		applyHeadFork(state, result)

	case "vault.reset":
		// The panel says what happened and the warning closes: the vault that was there
		// is gone, so leaving the confirm control open invites a second delete.
		elementHidden(ElementVaultDeleteWarn, true)
		jsSetBodyAttr("data-vault-open", "false")
		routeText(ElementVault, result.Text, "warn")

	case "vault.create", "vault.unlock":
		setInputValue(InputPassphrase, "")
		state.unlocked = true
		markVaultOpen(true)
		setVaultChip("unlocked", "ok")
		routeText(panelFor(result.Command), result.Text, "ok")

		//
		// Unlock also reports whether a sealed head came back. It is the one fact
		// that decides whether the next commands read the chains through gateways or
		// ask a static host for /rpc/, and it belongs on the head panel where the
		// operator can see it without opening the console.
		//
		if at := strings.Index(result.Text, "\nhead: "); at >= 0 {
			routeText(ElementHeadOut, strings.TrimSpace(result.Text[at+1:]), "ok")
		}

	case "vault.lock":
		setText(ElementBusy, "")
		state.unlocked = false
		state.selected = ""
		state.haveSummary = false
		markVaultOpen(false)
		setVaultChip("locked", "wait")
		routeText(panelFor(result.Command), result.Text, "ok")

	case "identity.set":
		routeText(panelFor(result.Command), result.Text, "ok")

		//
		// The secret has been sealed by the worker, so the field it was typed into is
		// cleared: a value left in an input is a secret on screen, in the accessibility
		// tree and in whatever a screenshot keeps.
		//
		setInputValue(InputIdentitySecret, "")
		setIdentitySecretOnce("")

	case "identity.generate":
		var view proto.IdentityView

		if err := proto.DecodeData(result, &view); err != nil {
			routeText(panelFor(result.Command), result.Text, "ok")
		} else {
			state.identity = view.Public
			routeText(result.Command, "identity generated: "+view.Public, "ok")
			setIdentitySecretOnce(view.Secret)
		}

	case "identity.status":
		state.identity = strings.TrimSpace(strings.TrimPrefix(result.Text, "identity:"))
		routeText(panelFor(result.Command), result.Text, "ok")
		renderSettings(state)

	case "proxy.status":
		state.proxy = proxyValue(result.Text)
		routeText(panelFor(result.Command), result.Text, "ok")
		fillInput(InputProxyURL, state.proxy)
		renderSettings(state)

	case "proxy.set":
		state.proxy = proxyValue(result.Text)
		routeText(panelFor(result.Command), result.Text, "ok")
		renderSettings(state)

	case "proxy.default":
		renderSettings(state)

	case "head.new-seed":
		// Two phrases, one per chain, in that order: BTC first, BLAKE second. They are
		// secrets, so they go into the masked fields and never into a visible panel.
		parts := strings.Split(strings.TrimSpace(result.Text), "\n")

		if len(parts) < 2 {
			routeText(ElementHeadOut, "new seed: the worker returned one phrase for two chains", "bad")

			break
		}

		setInputValue(InputHeadBTCPhrase, strings.TrimSpace(parts[0]))
		setInputValue(InputHeadBlakePhrase, strings.TrimSpace(parts[1]))
		routeText(ElementHeadOut, "two new seeds generated, one per chain; press Connect head", "ok")

	case "head.saved":
		//
		// A vault that holds a head connects it without anyone pressing Connect head.
		//
		// The plan is restored by the unlock; building it is a chain verification of
		// minutes, so it is queued here as a background command the operator is not waiting
		// on. It goes through the page's queue like everything else, which is what keeps it
		// from racing the command that is already in flight.
		//
		saved := strings.Contains(result.Text, "available")
		jsSetBodyAttr("data-head-saved", strconv.FormatBool(saved))

		if saved {
			state.headAttempts = 0
			jsSetBodyAttr("data-head-autoconnect", "running")
			state.queueOn(proto.Request{Command: "head.sync"})

			break
		}

		// No head: the wallet rows come from the node, which is the old arrangement and
		// still the one on a deployment that serves JSON-RPC.
		state.queueOn(proto.Request{Command: "wallets.status"})

	case "head.configure":
		// The seeds are sealed in the vault now; the page does not keep them.
		setInputValue(InputHeadBTCPhrase, "")
		setInputValue(InputHeadBlakePhrase, "")
		routeText(ElementHeadOut, result.Text, "ok")
		mark("data-head-configured")

	case "head.reveal-seed":
		// The words are shown and nothing else happens: no log line, no attribute, no
		// state that outlives the element they are printed in.
		elementHidden(ElementHeadSeedReveal, false)
		setText(ElementHeadSeedWords, result.Text)

	case "head.discover":
		renderGateways(result)

	case "head.chain-reset":
		// The chain store is gone, so nothing about the wallet's chain state is known
		// any more: the card says what to do next rather than showing stale zeros.
		jsSetBodyAttr("data-wallets-loaded", "false")
		routeText(ElementHeadOut, result.Text, "warn")

	case "head.sync":
		// The view a head sync returns is the head's own, so the marker follows it: a
		// sync that returned is a sync whose two chains were built and read.
		if renderWallets(state, result) {
			jsSetBodyAttr("data-wallets-loaded", "true")
		} else {
			jsSetBodyAttr("data-wallets-loaded", "false")
		}

		renderSettings(state)

		//
		// When this read was the automatic connect after an unlock, its outcome has to be
		// visible on the head card. An automatic connect that failed in the background and
		// said nothing is indistinguishable from one that never started, which is how an
		// operator ends up pressing Connect head without knowing why.
		//
		if bodyAttr("data-head-autoconnect") == "running" {
			if result.OK {
				jsSetBodyAttr("data-head-autoconnect", "ok")
				routeText(ElementHeadOut, "connected automatically; "+result.Text, "ok")
			} else {
				jsSetBodyAttr("data-head-autoconnect", "failed")
				routeText(ElementHeadOut, "the saved head did not connect on its own: "+
					result.Error+"\npress Connect head to try again, or Clear chain data and re-verify", "bad")
			}
		} else {
			routeText(ElementHeadOut, result.Text, "ok")
		}

	// A wallet read is the proof that a chain was read only when it came from a head: that
	// read needs a built head and two live gateways, while a node read succeeds as soon as
	// a wallet with the right name exists. The marker says which one happened, so a
	// deployment with no head never claims a verified chain, and a head's cards are not
	// reported as loaded before its chains are.
	case "wallets.status":
		loaded := renderWallets(state, result)
		renderSettings(state)

		if loaded {
			jsSetBodyAttr("data-wallets-loaded", "true")
		} else {
			jsSetBodyAttr("data-wallets-loaded", "false")
		}

	case "wallets.create":
		// Its own panel: the status read that follows replaces the wallets panel, and what
		// a create did ("created" or "already exists") is the one thing that read cannot
		// say.
		routeText(ElementWalletAction, result.Text, "ok")

	case "wallets.set":
		routeText(ElementWallets, result.Text, "ok")
		renderSettings(state)

	case "engine.status":
		renderHeights(result)
		routeText(ElementEngineStatus, result.Text, "ok")
		routeText("engine", result.Text, "ok")

	case "engine.list":
		routeText(ElementEngine, result.Text, "ok")

	case "engine.show":
		routeText(ElementEngine, result.Text, "ok")
		applySummary(state, result)

	case "engine.reconcile":
		applySummary(state, result)
		routeSwapSummary(state, result)

	case "engine.next":
		applyNext(state, result)

	case "engine.dashboard":
		applyDashboard(state, result)

	case "engine.resume-all":
		routeText("engine", result.Text, "ok")

	case "engine.new":
		applyAction(state, result, ElementEngineNewOut)

	case "engine.accept-offer":
		applyAction(state, result, ElementAcceptOut)

	case "engine.recovery-plan":
		routeText(ElementSwapRecovery, result.Text, "ok")

	case "market.relays":
		routeText(ElementMarketRelays, result.Text, "ok")
		routeText(ElementMarket, result.Text, "ok")
		state.relays = splitList(relayValue(result.Text))
		fillInput(InputRelays, strings.Join(state.relays, ", "))
		renderSettings(state)

	case "market.set-relays":
		state.relays = splitList(relayValue(result.Text))
		routeText(ElementMarketRelays, result.Text, "ok")
		renderSettings(state)

	case "market.publish", "market.take", "market.cancel", "market.accept-take",
		"market.accept-match", "market.accept-reverse-match", "market.accept-reverse-offer",
		"market.ignore-match":
		applyAction(state, result, ElementMarket)

	case "market.list":
		applyMarket(state, result)

	case "market.takes":
		applyTakes(state, result)

	case "market.matches":
		applyMatches(state, result)

	case "activity.list":
		applyActivity(state, result)

	case "activity.clear":
		applyActivityCleared(state, result)

	case "coord.mode":
		routeText(ElementCoordModeOut, result.Text, "ok")
		routeText(ElementCoord, result.Text, "ok")

	case "coord.set-mode":
		routeText(ElementCoordModeOut, result.Text, "ok")

	case "coord.open":
		routeText(ElementCoord, result.Text, "ok")

		// Opening a record from the coordination panel makes it the record the panel's
		// announce and receive buttons act on, which is what a person expects from the
		// command that just printed its id.
		if swapID := fieldValue(result.Text, "swap id:"); swapID != "" {
			state.selected = swapID
			setInputValue(InputSwapID, swapID)
		}

	default:
		if strings.HasPrefix(result.Command, "coord.") {
			routeText(ElementCoord, result.Text, "ok")

			return
		}

		applyAction(state, result, ElementSwapActionOut)
	}
}

// applyMarker records the document markers a successful command proves.
//
// A marker means the thing actually worked in this browser, which is the only reason to
// have one; it is set here, once, rather than by each panel's renderer.
func applyMarker(command string) {
	switch command {
	case "identity.set", "identity.generate":
		mark(IdentityVerifiedAttribute)

	case "proxy.set":
		mark(ProxyVerifiedAttribute)

	case "engine.status":
		mark(EngineVerifiedAttribute)

	case "market.list":
		mark(MarketVerifiedAttribute)
	}

	if strings.HasPrefix(command, "coord.") && strings.HasSuffix(command, ".receive") {
		mark(CoordVerifiedAttribute)
	}
}

// applySummary records the selected swap's summary and marks the view.
func applySummary(state *app, result proto.Result) {
	var summary proto.SwapSummary

	if err := proto.DecodeData(result, &summary); err != nil {
		consoleLog("page: " + result.Command + " returned no swap view: " + err.Error())

		return
	}

	state.summary = summary
	state.haveSummary = true
	state.selected = summary.SwapID

	renderSwap(state, summary)
}

// applyNext records the reconciliation's recommendation.
func applyNext(state *app, result proto.Result) {
	var action proto.ActionView

	if err := proto.DecodeData(result, &action); err != nil {
		return
	}

	if action.SwapID != "" && action.SwapID == state.selected {
		state.summary.NextAction = action.Kind
		state.summary.DecisionClass = action.DecisionClass
		state.summary.Reason = action.Reason

		renderSwapActions(state)
	}
}

// applyDashboard renders the Swaps screen.
func applyDashboard(state *app, result proto.Result) {
	var dashboard proto.DashboardView

	if err := proto.DecodeData(result, &dashboard); err != nil {
		consoleLog("page: dashboard returned no view: " + err.Error())

		return
	}

	state.dashboard = dashboard

	renderDashboard(state)
	renderHeightsText(dashboard.Heights)
}

// applyMarket renders the Market screen.
func applyMarket(state *app, result proto.Result) {
	var market proto.MarketView

	if err := proto.DecodeData(result, &market); err != nil {
		consoleLog("page: market returned no view: " + err.Error())

		return
	}

	//
	// A list read does not carry the takes or the matches: each is read by its own command,
	// and a periodic refresh that blanked them would erase the rows an operator is about to
	// act on. The panels keep what they last read until their own command replaces it.
	//
	if len(market.Matches) == 0 {
		market.Matches = state.market.Matches
	}

	if len(market.Takes) == 0 {
		market.Takes = state.market.Takes
	}

	state.market = market

	renderMarket(state)
	routeText(ElementMarket, result.Text, "ok")
}

// applyTakes records the takes of one offer and renders them.
func applyTakes(state *app, result proto.Result) {
	var market proto.MarketView

	if err := proto.DecodeData(result, &market); err != nil {
		return
	}

	state.market.Takes = market.Takes

	renderTakes(state.market)
	routeText(ElementMarket, result.Text, "ok")
}

// applyMatches records the matches naming this participant and renders them.
func applyMatches(state *app, result proto.Result) {
	var market proto.MarketView

	if err := proto.DecodeData(result, &market); err != nil {
		consoleLog("page: matches returned no view: " + err.Error())

		return
	}

	println("page: matches view: " + strconv.Itoa(len(market.Matches)) + " rows")

	state.market.Matches = market.Matches

	renderMatches(state.market)
	routeText(ElementMarket, result.Text, "ok")
}

// applyAction renders what an economic or coordination command did.
func applyAction(state *app, result proto.Result, panelID string) {
	var action proto.ActionView

	if err := proto.DecodeData(result, &action); err != nil {
		routeText(panelID, result.Text, "ok")
		consoleLog("page: " + result.Command + " returned no action view: " + err.Error())

		return
	}

	routeText(panelID, describeActionText(action), "ok")

	// The id a published event got is a fact the document carries, so a check can read it
	// without parsing the panel's prose.
	if action.Message != "" && strings.HasPrefix(result.Command, "market.") {
		jsSetBodyAttr("data-last-event-id", action.Message)
	}

	if action.SwapID != "" {
		state.selected = action.SwapID

		// The record's state moved, so the detail view is refreshed by the caller.
		state.haveSummary = false
	}
}

// actionHeading is the human name of an action.
//
// It is a table in Go rather than a heading in the page's JavaScript: the label is part of
// what the client says, and the page's job is to place text, not to invent it.
func actionHeading(kind string) string {
	switch kind {
	case "publish-market-offer":
		return "MARKET OFFER PUBLISHED"
	case "take-market-offer":
		return "MARKET OFFER TAKEN"
	case "publish-offer":
		return "OFFER PUBLISHED"
	case "accept-offer":
		return "OFFER ACCEPTED"
	case "receive-accept":
		return "ACCEPT RECEIVED"
	case "fund-blake":
		return "BLAKE FUNDED"
	case "fund-btc":
		return "BTC FUNDED"
	case "claim-btc":
		return "BTC CLAIMED"
	case "claim-blake":
		return "BLAKE CLAIMED"
	case "refund-btc":
		return "BTC REFUNDED"
	case "refund-blake":
		return "BLAKE REFUNDED"
	case "extract-secret":
		return "SECRET EXTRACTED"
	case "complete":
		return "SWAP COMPLETE"
	case "sync-funding", "sync-settlement":
		return "SYNCED"
	case "resume":
		return "RESUMED"
	case "recovery-plan":
		return "RECOVERY PLAN"
	case "watch-htlc":
		return "HTLC WATCHED"
	case "refresh-timeouts":
		return "TIMEOUTS REFRESHED"
	}

	return strings.ToUpper(strings.ReplaceAll(kind, "-", " "))
}

// fieldValue reads one "label: value" line out of a rendered result.
//
// It is used only for the coordination panel's own record id, which the panel printed from a
// command the operator typed; every view the UI renders comes from a structured result.
func fieldValue(text, label string) string {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)

		if strings.HasPrefix(trimmed, label) {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, label))
		}
	}

	return ""
}

// describeActionText is the panel rendering of an action, from the view.
//
// It is the same information the CLI prints, built from fields rather than from a string
// the page had to parse.
func describeActionText(action proto.ActionView) string {
	var builder strings.Builder

	heading := actionHeading(action.Kind)

	builder.WriteString(heading)
	builder.WriteString("\n" + strings.Repeat("=", len(heading)))

	if action.SwapID != "" {
		builder.WriteString("\nswap id:  " + action.SwapID)
	}

	if action.State != "" {
		builder.WriteString("\nstate:    " + action.State)
	}

	if action.TxID != "" {
		builder.WriteString("\ntxid:     " + action.TxID)
	}

	if action.BlockHash != "" {
		builder.WriteString("\nblock:    " + action.BlockHash)
	}

	if action.Pending {
		builder.WriteString("\nstatus:   pending (in the mempool)")
	}

	if action.Confirmed {
		builder.WriteString("\nstatus:   confirmed")
	}

	if action.Recovered {
		builder.WriteString("\nnote:     adopted from the record rather than signed now")
	}

	if action.FeeSats != "" && action.FeeSats != "0" {
		builder.WriteString("\nfee:      " + action.FeeSats + " sats")
	}

	if action.FeeRate != "" && action.FeeRate != "0" {
		builder.WriteString(" (" + action.FeeRate + " sat/vB)")
	}

	if action.Message != "" {
		builder.WriteString("\nmessage:  " + action.Message)
	}

	if action.Sender != "" {
		builder.WriteString("\nsender:   " + action.Sender)
	}

	if action.Start != "" || action.End != "" {
		builder.WriteString("\nstate:    " + action.Start + " -> " + action.End)
	}

	if action.Reason != "" {
		builder.WriteString("\nreason:   " + action.Reason)
	}

	for _, fact := range action.Details {
		builder.WriteString("\n" + fact.Label + ": " + fact.Value)
	}

	if action.Performed {
		builder.WriteString("\nperformed: yes")
	}

	return builder.String()
}

// stateText is how an automatic read's refusal is written into its panel: the command,
// then the reason, without the word ERROR, because nothing was attempted by the operator
// and nothing was lost.
func stateText(command, err string) string {
	return command + ": " + err
}

// isBackgroundState reports a refusal that describes the deployment rather than the
// command: no node to reach, no proxy configured, a head that has not been connected.
// None of these is something the operator did wrong in this moment, and none is fixed by
// pressing the same button again.
func isBackgroundState(command, err string) bool {
	if !isAutomaticRead(command) {
		return false
	}

	for _, phrase := range []string{
		"no chain data source",
		"no proxy address",
		"a head is saved but not connected",
	} {
		if strings.Contains(err, phrase) {
			return true
		}
	}

	return false
}

// queueOn queues a request from a result handler.
//
// applyResult has no link, seq or queue of its own; a result that implies a follow-up - a
// saved head that should connect itself - asks the page, which does.
func (s *app) queueOn(request proto.Request) {
	if s.refresh == nil || s.link == nil || s.seq == nil {
		return
	}

	queueCommand(s.refresh, s, *s.link, s.seq, request)
}

// defaultHeadRelay is the relay the card carries for the deployed app.
const defaultHeadRelay = "wss://swaprelay.smesh.lol"
