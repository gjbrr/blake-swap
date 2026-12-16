package worker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/gjbrr/blake-swap/pkg/client"
	"github.com/gjbrr/blake-swap/pkg/model"
	"github.com/gjbrr/blake-swap/pkg/nostr"
	"github.com/gjbrr/blake-swap/pkg/platform"
	"github.com/gjbrr/blake-swap/pkg/proto"
	"github.com/gjbrr/blake-swap/pkg/store"
)

// vaultDomain is the worker's encrypted-state domain.
//
// It owns the one thing the page must never hold: the derived key. The page asks for
// operations; the key stays in this instance, and the storage underneath it is
// IndexedDB sealed by pkg/client.
//
// The command names are the engine's, not a second vocabulary: "vault.create",
// "vault.unlock", "vault.lock", "vault.status", "state.put", "state.get". A page that
// can speak these can do nothing the CLI could not, which is the property that keeps
// two front ends from drifting.
type vaultDomain struct {
	kv       platform.KV
	random   io.Reader
	store    *client.Encrypted
	unlocked bool
	// defaultProxy is the page's own origin, offered as the proxy when none is
	// configured. It is memory only: where this document was loaded from is not a
	// setting worth sealing, and it must never overwrite one the operator chose.
	defaultProxy string
	// pageOrigin is the origin the document reported, which is what decides
	// whether a stored proxy with an http:// scheme can be used at all.
	pageOrigin string
	// walletSnapshot reads the head wallet's own documents for a backup. It is nil
	// when the build has no head: a node-wallet participant's coins are the node's,
	// and the vault already says which wallets to ask for.
	walletSnapshot func(context.Context) ([]byte, error)
}

// NewVaultDomain builds a vault domain over any KV and entropy source.
//
// The browser passes IndexedDB and WebCrypto; a test passes memory and crypto/rand. The
// dispatch below is the same code either way, which is the only way a browser-only
// command can be tested.
func NewVaultDomain(kv platform.KV, random io.Reader) *vaultDomain {
	if random == nil {
		random = rand.Reader
	}

	return &vaultDomain{kv: kv, random: random}
}

// Run executes one command, for callers that hold the domain directly.
func (d *vaultDomain) Run(ctx context.Context, command string, args map[string]string) proto.Result {
	return d.handle(ctx, proto.Request{Command: command, Args: args})
}

// handle runs one vault command.
func (d *vaultDomain) handle(ctx context.Context, request proto.Request) proto.Result {
	switch request.Command {
	case "vault.status":
		exists, err := client.Exists(ctx, d.kv)

		if err != nil {
			return failed(request.Command, err)
		}

		text := "vault: absent"

		if exists {
			text = "vault: present"
		}

		if d.unlocked {
			text += "\nunlocked: yes"
		} else {
			text += "\nunlocked: no"
		}

		return proto.Result{Command: request.Command, OK: true, Text: text}

	case "vault.create":
		passphrase := request.Args["passphrase"]

		if passphrase == "" {
			return proto.Result{
				Command: request.Command,
				Error:   "a vault needs a passphrase",
			}
		}

		created, err := client.CreateWith(ctx, d.kv, passphrase, d.random)

		if err != nil {
			return failed(request.Command, err)
		}

		d.store = created
		d.unlocked = true

		return proto.Result{
			Command: request.Command, OK: true, Text: "vault created and unlocked",
		}

	case "vault.reset":
		//
		// Deleting a vault destroys every sealed value: the identity, the settings, the
		// head plan and with it both seed phrases. It is the only way to start over, and
		// it is the one command that must not be reachable by a stray click, so it
		// requires the caller to say the word. A request that does not carry it is
		// refused rather than quietly obeyed.
		//
		if strings.TrimSpace(request.Args["confirm"]) != "delete" {
			return proto.Result{
				Command: request.Command,
				Error: "a vault delete must be confirmed: this removes the identity, the " +
					"settings and the head's seed phrases and cannot be undone",
			}
		}

		keys, err := d.kv.Keys(ctx, "")

		if err != nil {
			return failed(request.Command, err)
		}

		for _, key := range keys {
			if err := d.kv.Delete(ctx, key); err != nil {
				return failed(request.Command, err)
			}
		}

		d.store = nil
		d.unlocked = false

		return proto.Result{
			Command: request.Command, OK: true,
			Text: "vault deleted: " + itoa(uint32(len(keys))) + " sealed values removed; create a new vault",
		}

	case "vault.unlock":
		passphrase := request.Args["passphrase"]

		if passphrase == "" {
			return proto.Result{Command: request.Command, Error: "a passphrase is required"}
		}

		opened, err := client.OpenWith(ctx, d.kv, passphrase, d.random)

		if err != nil {
			return failed(request.Command, err)
		}

		d.store = opened
		d.unlocked = true

		return proto.Result{Command: request.Command, OK: true, Text: "vault unlocked"}

	case "vault.lock":
		d.store = nil
		d.unlocked = false

		return proto.Result{Command: request.Command, OK: true, Text: "vault locked"}

	case "activity.list":
		return d.listActivity(ctx, request)

	case "activity.clear":
		return d.clearActivity(ctx, request)

	case "state.put":
		if d.store == nil {
			return proto.Result{Command: request.Command, Error: "the vault is locked"}
		}

		// The record is a whole swap, because that is the only thing the store holds:
		// a debug "put any blob" command would be a second storage API.
		record, err := decodeSwap(request.Args["json"])

		if err != nil {
			return failed(request.Command, err)
		}

		//
		// The role is the caller's, because this command exists to seed a record in a
		// test and a seeded Bob record must be stored as Bob's. The store itself refuses a
		// save that would change an existing record's side.
		//
		role := strings.TrimSpace(request.Args["role"])

		if role == "" {
			role = store.Alice
		}

		if err := d.store.Save(ctx, role, record); err != nil {
			return failed(request.Command, err)
		}

		return proto.Result{
			Command: request.Command, OK: true, Text: "saved " + record.SwapID,
		}

	case "state.get":
		if d.store == nil {
			return proto.Result{Command: request.Command, Error: "the vault is locked"}
		}

		swapID := request.Args["swap_id"]

		record, err := d.store.Load(ctx, swapID)

		if err != nil {
			return failed(request.Command, err)
		}

		return proto.Result{
			Command: request.Command,
			OK:      true,
			Text:    "loaded " + record.SwapID + " state " + string(record.State),
		}

	case "vault.export":
		return d.exportVault(ctx, request)

	case "vault.import":
		return d.importVault(ctx, request)

	case "vault.crypto":
		buffer := make([]byte, 32)

		n, err := platform.ReadRandom(buffer)

		if err != nil {
			return failed(request.Command, err)
		}

		return proto.Result{
			Command: request.Command,
			OK:      true,
			Text:    "random ok: " + itoa(uint32(n)) + " bytes, first " + itoa(uint32(buffer[0])),
		}

	case "vault.selftest":
		//
		// A self-test that runs where the client actually runs: it seals a real swap
		// record, reopens it, and checks the two agree. It uses a memory KV so it
		// leaves the user's vault alone, while still exercising the whole encrypted
		// path inside the wasm instance — the one place a native test cannot reach.
		//
		return vaultSelfTest()

	case "identity.set":
		secret := strings.TrimSpace(request.Args["secret"])

		if secret == "" {
			return proto.Result{Command: request.Command, Error: "a participant secret is required"}
		}

		key, err := nostr.NewKey(secret)

		if err != nil {
			return failed(request.Command, err)
		}

		if err := d.writeSecret(ctx, SecretIdentity, key.Secret); err != nil {
			return failed(request.Command, err)
		}

		return proto.Result{
			Command: request.Command, OK: true, Text: "identity set: " + key.Public,
		}

	case "identity.status":
		secret, err := d.readSecret(ctx, SecretIdentity)

		if err != nil {
			return failed(request.Command, err)
		}

		if secret == "" {
			return proto.Result{Command: request.Command, OK: true, Text: "identity: absent"}
		}

		key, err := nostr.NewKey(secret)

		if err != nil {
			return failed(request.Command, err)
		}

		return proto.Result{
			Command: request.Command, OK: true, Text: "identity: " + key.Public,
		}

	case "wallets.set":
		return d.setWallets(ctx, request)

	case "ui.get":
		if d.store == nil {
			return proto.Result{Command: request.Command, Error: "the vault is locked"}
		}

		selected, err := d.readSecret(ctx, SecretUISelected)

		if err != nil {
			return failed(request.Command, err)
		}

		return proto.Result{
			Command: request.Command, OK: true, Text: "selected: " + selected,
		}

	case "ui.set":
		if d.store == nil {
			return proto.Result{Command: request.Command, Error: "the vault is locked"}
		}

		value := strings.TrimSpace(request.Args["selected"])

		if value != "" {
			if err := store.ValidateSwapID(value); err != nil {
				return failed(request.Command, err)
			}
		}

		if err := d.writeSecret(ctx, SecretUISelected, value); err != nil {
			return failed(request.Command, err)
		}

		return proto.Result{Command: request.Command, OK: true, Text: "selected: " + value}

	case "identity.generate":
		return d.generateIdentity(ctx, request)

	case "proxy.default":
		//
		// The page supplies its own origin so that an app served by a server can reach
		// the nodes it is already talking to. It is a fact about where this document was
		// loaded from, not a protocol decision.
		//
		// It does not overwrite a proxy the operator configured, but it does replace one
		// that an earlier page load supplied. The two are different statements and were
		// indistinguishable before: a value sealed as the origin of a deployment that has
		// since moved to https:// outlived the origin it described, and every chain read
		// then went to an http:// URL the browser blocks as mixed content, with an error
		// naming neither the scheme nor the page.
		//
		d.defaultProxy = strings.TrimRight(strings.TrimSpace(request.Args["url"]), "/")
		d.pageOrigin = d.defaultProxy
		logf("proxy.default: received " + d.defaultProxy)

		if d.store != nil {
			//
			// An unreadable operator flag is not the same as an absent one. Reading it as
			// absent would let the page overwrite a proxy the operator set, which is the
			// decision this flag exists to protect, so the read failure is reported and
			// nothing is written.
			//
			operator, err := d.readSecret(ctx, secretProxyOperator)

			if err != nil {
				return failed(request.Command,
					fmt.Errorf("reading the operator's proxy flag: %w", err))
			}

			if operator != "true" {
				if err := d.writeSecret(ctx, SecretProxy, d.defaultProxy); err != nil {
					return failed(request.Command, err)
				}

				if err := d.writeSecret(ctx, secretProxyOrigin, "true"); err != nil {
					return failed(request.Command,
						fmt.Errorf("recording that the proxy came from the page: %w", err))
				}
			}
		}

		return proto.Result{
			Command: request.Command, OK: true, Text: "proxy default: " + d.defaultProxy,
		}

	case "proxy.set":
		value := strings.TrimRight(strings.TrimSpace(request.Args["url"]), "/")

		if value == "" {
			return proto.Result{Command: request.Command, Error: "a proxy URL is required"}
		}

		if err := d.writeSecret(ctx, SecretProxy, value); err != nil {
			return failed(request.Command, err)
		}

		// An operator decision outranks the page's own origin from here on. If the flag
		// cannot be written the decision is not recorded, and silently continuing would
		// let the next page load overwrite the URL that was just set.
		if err := d.writeSecret(ctx, secretProxyOperator, "true"); err != nil {
			return failed(request.Command,
				fmt.Errorf("recording the operator's proxy flag: %w", err))
		}

		return proto.Result{
			Command: request.Command, OK: true, Text: "proxy set: " + value,
		}

	case "proxy.status":
		value, err := d.readSecret(ctx, SecretProxy)

		if err != nil {
			return failed(request.Command, err)
		}

		if value == "" {
			return proto.Result{Command: request.Command, OK: true, Text: "proxy: absent"}
		}

		return proto.Result{
			Command: request.Command, OK: true, Text: "proxy: " + value,
		}

	case "state.list":
		if d.store == nil {
			return proto.Result{Command: request.Command, Error: "the vault is locked"}
		}

		ids, err := d.store.List(ctx)

		if err != nil {
			return failed(request.Command, err)
		}

		if len(ids) == 0 {
			return proto.Result{Command: request.Command, OK: true, Text: "no swaps"}
		}

		return proto.Result{
			Command: request.Command, OK: true, Text: strings.Join(ids, "\n"),
		}
	}

	return proto.Result{
		Command: request.Command,
		Error:   fmt.Sprintf("unknown command: %s", request.Command),
	}
}

// The proxy has two possible authors, and they outrank each other differently: the page's
// origin is a fact that changes when the deployment does, and an operator's setting is a
// decision that must survive it.
const (
	secretProxyOperator = "proxy.operator"
	secretProxyOrigin   = "proxy.origin"
)

// proxyAddress is the proxy the engine should use.
//
// A configured proxy always wins. The page's origin is the fallback, which is what makes
// a browser served by cmd/server work with no setup: the server already proxies the two
// chains on its own origin.
func (d *vaultDomain) proxyAddress(ctx context.Context) (string, error) {
	stored, err := d.readSecret(ctx, SecretProxy)

	if err != nil {
		return "", err
	}

	if stored != "" {
		//
		// A stored proxy with a scheme the document cannot use is a stale value, not a
		// configuration: an https:// page can never POST to http://, and the browser
		// blocks it before the request leaves. Reporting it here names the cause
		// instead of letting it surface as a bare network error.
		//
		if page := strings.TrimSpace(d.pageOrigin); page != "" &&
			strings.HasPrefix(page, "https://") && strings.HasPrefix(stored, "http://") {
			return "", fmt.Errorf(
				"the saved proxy is %q but this page is served over https, so the browser "+
					"will block it: set the proxy to %s or leave it unset", stored, d.defaultProxy)
		}

		return stored, nil
	}

	return d.defaultProxy, nil
}

// setWallets stores the four wallet names.
//
// The names are validated as names rather than as a set of known values: a node may call
// its wallets anything, and the client's job is to refuse what a node cannot accept, not
// to choose for it. What is refused is the shapes that turn into a URL path or a shell
// token: empty, whitespace, slashes, dots-only, and anything unexpected in a wallet name.
func (d *vaultDomain) setWallets(ctx context.Context, request proto.Request) proto.Result {
	if d.store == nil {
		return proto.Result{Command: request.Command, Error: "the vault is locked"}
	}

	pairs := []struct {
		argument string
		name     string
		label    string
	}{
		{"blake", SecretWalletBlake, "BLAKE wallet"},
		{"btc", SecretWalletBTC, "BTC wallet"},
		{"blake_watch", SecretWalletBlakeWatch, "BLAKE watch-only wallet"},
		{"btc_watch", SecretWalletBTCWatch, "BTC watch-only wallet"},
	}

	for _, pair := range pairs {
		value := strings.TrimSpace(request.Args[pair.argument])

		if value == "" {
			return proto.Result{
				Command: request.Command,
				Error:   pair.label + " name is required",
			}
		}

		if err := validateWalletName(value); err != nil {
			return proto.Result{
				Command: request.Command,
				Error:   pair.label + ": " + err.Error(),
			}
		}

		if err := d.writeSecret(ctx, pair.name, value); err != nil {
			return failed(request.Command, err)
		}
	}

	return proto.Result{
		Command: request.Command, OK: true, Text: "wallets set",
	}
}

// validateWalletName refuses a name a node would not accept.
func validateWalletName(name string) error {
	if len(name) > 64 {
		return fmt.Errorf("name is longer than 64 characters")
	}

	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '-', r == '_':
			continue
		default:
			return fmt.Errorf("name may contain only letters, digits, '-' and '_'")
		}
	}

	if strings.HasPrefix(name, "-") {
		return fmt.Errorf("name may not start with '-'")
	}

	return nil
}

// generateIdentity creates a new Nostr key, seals it, and returns the secret exactly
// once.
//
// The secret is in the reply because a person must be able to write their key down, and
// that is the only moment it can be shown: after this reply the worker holds it sealed
// and the page holds nothing. Storing it nowhere else is the whole design.
func (d *vaultDomain) generateIdentity(ctx context.Context, request proto.Request) proto.Result {
	if d.store == nil {
		return proto.Result{Command: request.Command, Error: "the vault is locked"}
	}

	existing, err := d.readSecret(ctx, SecretIdentity)

	if err != nil {
		return failed(request.Command, err)
	}

	//
	// Replacing a key silently would orphan every swap pinned to the old one, so a
	// second generate is refused unless the caller says it means it.
	//
	if existing != "" && !strings.EqualFold(strings.TrimSpace(request.Args["replace"]), "true") {
		key, err := nostr.NewKey(existing)

		if err != nil {
			return failed(request.Command, err)
		}

		return proto.Result{
			Command: request.Command,
			Error: "an identity is already configured (" + key.Public +
				"); pass replace=true to create a new one",
		}
	}

	secret, err := generateSecret()
	key, err := nostr.NewKey(secret)

	if err != nil {
		return failed(request.Command, err)
	}

	if err := d.writeSecret(ctx, SecretIdentity, key.Secret); err != nil {
		return failed(request.Command, err)
	}

	return withView(proto.Result{
		Command: request.Command,
		OK:      true,
		Text:    "identity generated: " + key.Public,
	}, proto.IdentityView{Public: key.Public, Secret: key.Secret})
}

// generateSecret makes a fresh 32-byte key as hex.
func generateSecret() (string, error) {
	buffer := make([]byte, 32)

	if _, err := io.ReadFull(randomReader{}, buffer); err != nil {
		return "", err
	}

	return hex.EncodeToString(buffer), nil
}

// vaultSelfTest runs the encrypted round trip in the browser.
func vaultSelfTest() proto.Result {
	ctx := context.Background()

	logf("selftest: start")

	kv := platform.NewMemoryKV()

	logf("selftest: creating the vault (key derivation)")

	created, err := client.CreateWith(ctx, kv, "selftest passphrase", platform.Reader{})

	if err != nil {
		return failed("vault.selftest", err)
	}

	logf("selftest: creating a record")

	record, err := model.New(randomReader{}, model.NewParams{
		BlakeAmount:  1_000_000,
		BTCSats:      25_000,
		BlakeTimeout: 500,
		BTCTimeout:   400,
	})

	if err != nil {
		return failed("vault.selftest", err)
	}

	logf("selftest: sealing the record")

	if err := created.Save(ctx, store.Alice, record); err != nil {
		return failed("vault.selftest", err)
	}

	logf("selftest: loading it back")

	loaded, err := created.Load(ctx, record.SwapID)

	if err != nil {
		return failed("vault.selftest", err)
	}

	if loaded.SwapID != record.SwapID || loaded.SecretHash != record.SecretHash {
		return proto.Result{
			Command: "vault.selftest",
			Error:   "the record did not survive the encrypted round trip",
		}
	}

	logf("selftest: checking a wrong passphrase is refused")

	// The same store must refuse a wrong passphrase, or the vault's guarantee is
	// decorative.
	if _, err := client.Open(ctx, kv, "wrong passphrase"); err == nil {
		return proto.Result{
			Command: "vault.selftest",
			Error:   "a wrong passphrase opened the vault",
		}
	}

	logf("selftest: done")

	return proto.Result{
		Command: "vault.selftest",
		OK:      true,
		Text:    "encrypted round trip ok: " + loaded.SwapID,
	}
}

// randomReader is the platform's entropy source.
type randomReader struct{}

// Read fills p from the platform's cryptographic random source.
func (randomReader) Read(p []byte) (int, error) { return platform.ReadRandom(p) }

// readSecret reads a named sealed value from the vault.
func (d *vaultDomain) readSecret(ctx context.Context, name string) (string, error) {
	if d.store == nil {
		return "", fmt.Errorf("the vault is locked")
	}

	value, found, err := d.store.GetSecret(ctx, name)

	if err != nil {
		return "", err
	}

	if !found {
		return "", nil
	}

	return string(value), nil
}

// writeSecret stores a named sealed value.
func (d *vaultDomain) writeSecret(ctx context.Context, name, value string) error {
	if d.store == nil {
		return fmt.Errorf("the vault is locked")
	}

	return d.store.PutSecret(ctx, name, []byte(value))
}

// itoa renders an unsigned integer without pulling in formatting paths.
func itoa(value uint32) string {
	if value == 0 {
		return "0"
	}

	var digits []byte

	for value > 0 {
		digits = append([]byte{byte('0' + value%10)}, digits...)
		value /= 10
	}

	return string(digits)
}

// logf writes one diagnostic line through the platform console.
func logf(message string) { platform.PrintConsole{}.Log("worker: " + message) }

// failed renders an error result.
func failed(command string, err error) proto.Result {
	return proto.Result{Command: command, Error: err.Error()}
}

// decodeSwap parses a swap record from JSON.
func decodeSwap(encoded string) (*model.Swap, error) {
	if encoded == "" {
		return nil, fmt.Errorf("no record supplied")
	}

	return model.Decode([]byte(encoded), nil)
}

// handleCommand dispatches one command envelope.
//
// It exists so the worker's loop has one place that knows how a command becomes a
// result, and so a new domain is a case in a dispatch rather than a second protocol.
func handleCommand(
	ctx context.Context,
	vault *vaultDomain,
	engine *engineDomain,
	market *marketDomain,
	settlement *coordDomain,
	body string,
) proto.Result {
	request, err := proto.DecodeRequest(body)

	if err != nil {
		return proto.Result{Command: "", Error: err.Error()}
	}

	println("worker: command " + request.Command)

	//
	// The head's background service shares this thread with every command, so it must not
	// start a pass while one is running: the pass holds the command's relay reads past
	// their budget, which is how a publish timed out against a relay that answers in
	// milliseconds. Every command counts, not only the engine's.
	//
	engine.enterCommand()
	defer engine.leaveCommand()

	result := dispatchToDomain(ctx, vault, engine, market, settlement, request)

	// The one place an activity entry is written: after the domain answered, before the
	// result is encoded, so no domain has to know the log exists.
	recordActivity(ctx, vault, request, result, time.Now())

	return result
}

// vaultPrefixes are the command families the vault domain answers. The routing rule
// is data so it can be read without scanning the switch.
var vaultPrefixes = []string{
	"vault.",
	"activity.",
	"state.",
	"identity.",
	"proxy.",
	"wallets.",
	"ui.",
}

// engineConfigCommands configure the head and are answered by the engine even
// though they read as vault commands.
var engineConfigCommands = map[string]bool{
	"wallets.status": true,
	"wallets.create": true,
}

// isVaultCommand reports whether the vault domain answers this command.
func isVaultCommand(command string) bool {
	for _, prefix := range vaultPrefixes {
		if strings.HasPrefix(command, prefix) {
			return true
		}
	}

	return false
}

// handleVaultCommand answers one vault-domain command and applies the engine
// side effects that follow three of them.
func handleVaultCommand(
	ctx context.Context, request proto.Request, vault *vaultDomain, engine *engineDomain,
) proto.Result {
	result := vault.handle(ctx, request)

	// An imported vault replaces the store the head was built from; the next
	// configure must build against the imported one, not the old engine.
	if request.Command == "vault.import" && result.OK && engine != nil {
		engine.resetHead()
	}

	// A deleted vault destroys the seeds the head was built from, so the wallet
	// derived from them and the plan holding them both go with it.
	if request.Command == "vault.reset" && result.OK && engine != nil {
		engine.vaultDeleted()
	}

	//
	// A sealed head is rebuilt on unlock. Without this a reload starts in node
	// mode and the first commands ask a static host for /rpc/, so the operator
	// has to reconnect a head that was already saved. A failure to connect is
	// reported on the result rather than replacing it: the vault did unlock, and
	// the head retries on the next command.
	//
	if request.Command == "vault.unlock" && result.OK && engine != nil {
		restored, err := engine.restoreHead(ctx)

		switch {
		case restored && err != nil:
			result.Text += "\nhead: " + err.Error()
			logf("head: " + err.Error())
		case restored:
			// The plan is back; the page's own queue sends the read that builds it, so
			// the connect is automatic without a second builder racing the command loop.
			result.Text += "\nhead: restored; connecting it"
			logf("head: restored; connecting it")
		case err != nil:
			result.Text += "\nhead: " + err.Error()
			logf("head: " + err.Error())
		}
	}

	return result
}

// dispatchToDomain routes one request to the domain that answers it.
//
// The rule is a prefix table, read top to bottom, with exact matches first:
//
//	wallets.status, wallets.create   engine   (exact: they configure the head)
//	vault.*, activity.*, state.*,
//	identity.*, proxy.*, wallets.*,
//	ui.*                            vault
//	everything else                  the settlement and market domains
//
// The two exact names are ahead of the wallets. prefix because they build the head
// the rest of the vault commands operate on; a rename on either side has to be made
// in both lists, and the default branch answers "unsupported command" so a typo is
// loud rather than routed to the wrong domain.
func dispatchToDomain(
	ctx context.Context,
	vault *vaultDomain,
	engine *engineDomain,
	market *marketDomain,
	settlement *coordDomain,
	request proto.Request,
) proto.Result {
	switch {
	case engineConfigCommands[request.Command]:
		return engine.Handle(ctx, request)
	case isVaultCommand(request.Command):
		return handleVaultCommand(ctx, request, vault, engine)

	case strings.HasPrefix(request.Command, "engine."),
		strings.HasPrefix(request.Command, "head."),
		strings.HasPrefix(request.Command, "chain."):
		return engine.Handle(ctx, request)
	case strings.HasPrefix(request.Command, "market."):
		if market == nil {
			return proto.Result{
				Command: request.Command,
				Error:   "this worker has no market domain",
			}
		}

		return market.Handle(ctx, request)
	case strings.HasPrefix(request.Command, "coord."):
		if settlement == nil {
			return proto.Result{
				Command: request.Command,
				Error:   "this worker has no coordination domain",
			}
		}

		return settlement.Handle(ctx, request)
	}

	return proto.Result{
		Command: request.Command,
		Error:   "unsupported command: " + request.Command,
	}
}
