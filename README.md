# BTC ↔ BLAKE Atomic Swap

Experimental peer-to-peer atomic swaps between Bitcoin and the BLAKE
Bitcoin fork using Bitcoin-style HTLCs and Nostr coordination.

**Status:** two-host regtest reference implementation, reproduced
successfully in both physical directions.

**Do not use with valuable funds.**

## Using this with an AI assistant

The current reference implementation can be operated manually or with an
AI assistant guiding the operator one command at a time.

Give the assistant this repository and ask it to read
[`docs/CONTEXT.md`](docs/CONTEXT.md) first. That handoff is the map of
what the code does, how this tree relates to the StartOS package, and
which older notes have drifted. Then ask it:

> Help me operate a BTC ↔ BLAKE atomic swap using this repository.
> Read the README and relevant documentation first. Guide me one command
> at a time and explain what each command will do before I run it.
> Never fund a swap, broadcast a transaction, reveal a secret, withdraw
> funds, or make another economic commitment without my explicit approval.
> Stop if the repository state or command output differs from what you
> expect.

Start on regtest. This is experimental, unaudited software; do not use
valuable funds.

---

## What has been demonstrated

The reference implementation has completed BTC ↔ BLAKE atomic swaps
across two independently configured Linux hosts with:

- independent Bitcoin and BLAKE nodes,
- separate wallets and participant state,
- separate Nostr identities,
- authenticated market coordination,
- explicit initial BLAKE funding,
- independent HTLC verification,
- chain-based restart and recovery,
- Bitcoin revelation of the hashlock secret,
- Bob recovering that secret directly from Bitcoin,
- settlement without requiring Nostr economic messages,
- dynamic Alice/Bob role assignment in both physical directions.

The practical clean-room reproduction baseline is:

```text
3ac62777eb3e47a5ed99f7000f4f4015a0a6c318
```

The documentation in this tree is aligned with:

```text
f61eeb285914216ec130fe78d1b8c635d3e28315
```

Use the same commit on both hosts.

---

## Local swap demo (no live chain)

The CLI engine can complete a swap between two participants on this machine
without a public relay, a live chain or the nostrino gateway:

```bash
scripts/test-nodes start     # the two regtest nodes (the demo does this too)
make demo                    # one command: wallets, two participants, full swap
make flow                    # happy, refund, recovery, market and the nostrino pull
```

`make demo` runs the real engine, real HTLC funding/claims, real PSBT
finalisation and the real file coordination protocol against the regtest rig.
It prints the swap id, every stage, the final states and a workdir with logs,
records and sourceable participant environments. See
[`docs/DEMO.md`](docs/DEMO.md).

`make flow` runs the proven command-line scenarios: happy path, both-leg
refund, recovery from chain evidence only, market negotiation and settlement,
and a local two-chain nostrino gateway pull. See
[`docs/CLI_FLOW.md`](docs/CLI_FLOW.md). `make nostrino-live` diagnoses a public
gateway instead of the local one; the results and the two-chain sync evidence
are in [`docs/NOSTRINO_PULL.md`](docs/NOSTRINO_PULL.md).

> **Status note, 2026-12-09.** The CLI path above is the reference. The browser runs the same
> engine behind `pkg/worker`: the local wallet is wired into the worker, node-wallet RPC is
> still refused in wasm (`pkg/chain/nodewallet_js.go`), and the fund/claim path through the
> browser has not been re-verified end to end. The dev proxy binds loopback and refuses a wider
> address unless `-allow-remote` is passed. What is open is in
> [`docs/AUDIT_2026-11-20.md`](docs/AUDIT_2026-11-20.md), again at `77a3b43` in
> [`docs/AUDIT_2026-12-09.md`](docs/AUDIT_2026-12-09.md), and again at `590fb89` in
> [`docs/AUDIT_2026-12-16.md`](docs/AUDIT_2026-12-16.md). The strict
> fork-native UTXO rule — and why the current CLI does not yet enforce it — is
> in [`docs/FORK_NATIVE.md`](docs/FORK_NATIVE.md).

---

## How it works, in one paragraph

Alice sells BLAKE and buys BTC; Bob sells BTC and buys BLAKE. Alice
generates a 32-byte secret `S` and commits to `H = SHA256(S)`. Both
chains receive an HTLC committing to the same `H`: on BLAKE, Bob can
claim with the preimage and Alice can refund after a timelock; on
Bitcoin the parties are swapped. Alice funds BLAKE first, Bob funds
Bitcoin second, and Alice then claims Bitcoin — which reveals `S` in
the Bitcoin witness. Bob reads `S` from the confirmed Bitcoin
transaction and uses it to claim BLAKE. Nostr carries the negotiation
and the settlement announcements; the chains carry the truth.

---

## Requirements

| Requirement | Notes |
|---|---|
| Python 3.12–3.13 | supported range is declared by `pyproject.toml` |
| `coincurve` | BIP-340 Schnorr signing and verification |
| `websockets` | Nostr transport |
| Bitcoin Core | the BTC chain (regtest) |
| BLAKE (Bitcoin fork) | the BLAKE chain (regtest) |
| Nostr relays | coordination; defaults in `docs/REGTEST_TWO_HOST.md` |

Pinned versions are in `requirements.txt`:

```bash
python3 -m venv "$HOME/blake-swap-venv"
"$HOME/blake-swap-venv/bin/pip" install -r requirements.txt
```

The helper scripts prefer `$HOME/blake-swap-venv/bin/python3` and fall
back to `python3`. `scripts/test.sh` additionally accepts a
project-local `.venv`.

---

## Quick start

The full two-host procedure is in `docs/REGTEST_TWO_HOST.md`. In short,
on each host:

```bash
# 1. Start Bitcoin and BLAKE regtest nodes, and peer them to the
#    canonical hub host on each chain.

# 2. Create this participant's wallets, keys, and profile.
./scripts/setup-participant alice        # or: bob

# 3. Load the generated profile (do this in every new shell).
source scripts/participant-env

# 4. Verify local prerequisites and cross-host synchronization.
./scripts/blake-health scripts/participant-env
./scripts/blake-peer-health scripts/participant-env

# 5. Trade.
./scripts/blake market
./scripts/blake offer blake-for-btc --blake 1 --sats 370000 --minutes 30
./scripts/blake next
./scripts/blake fund
./scripts/blake resume
```

`scripts/blake` is the operator interface. There is a smaller
market-only wrapper at `scripts/blake-swap`, and the underlying engine
is `src/swap_v2.py` with 59 subcommands. The Go CLI
dispatches 58 of them; `mainnet-preflight` stays on this engine. See
`docs/MAINNET.md`.

### Safety model

- `next` performs **only** unambiguous non-economic coordination, and
  never moves funds.
- Initial BLAKE funding is **always** an explicit `fund` commitment.
- `resume` / `resume-all` handle only post-funding settlement and
  recovery.
- Ambiguous IDs or multiple live choices fail closed.
- `dismiss` is local archival and refuses any swap that may hold funds.

Mainnet funding, claims, and refunds are a separate opt-in, and only for
`blake-for-btc`. `btc-for-blake` stays disabled. The switches, the
checkpoint, and the checks that still apply are in `docs/MAINNET.md`.
This remains unaudited: do not use it with valuable funds.

---

## Repository layout

```
src/
  swap_v2.py               the engine: protocol, Nostr, market, reconcile, CLI
  swap_wire.py             dependency-free wire-format validator
  swap_agent.py            headless per-role polling daemon
  swap_timeout_policy.py   CLTV / timeout budget math
  fee_policy.py            dynamic fee selection with a fail-closed cap

docs/
  PROTOCOL.md              protocol specification
  WIRE_PROTOCOL.md         message formats
  REGTEST_TWO_HOST.md      two-host reproduction guide
  PERFORMANCE_AND_RECOVERY.md  design rationale and performance notes
  reverse-swap-e2e-checkpoint.md   historical evidence
  two_host_Regtest.md             historical (earlier topology)
  V1_9_TWO_HOST_INDEPENDENT_NODES.md  historical (earlier checkpoint)

scripts/
  blake                    primary operator interface
  blake-swap               market-only wrapper
  swap                     strict participant-profile guard -> engine
  blake-service            start/stop/status/logs for the runner
  blake-health             local prerequisite check
  blake-peer-health        cross-host sync and checkpoint check
  setup-participant        create wallets, keys, and profile
  market-view              print open offers
  test.sh                  test runner
  stability-check          static safety-invariant checks
  wire_inventory.py        regenerate the wire message inventory

tests/                     65 suites: unit tests and regtest integration
tools/minimal_*.py         independent wire-message producers
tools/minimal_nip44.py     standalone NIP-44 v2 implementation (cross-checks src/nip44.py)
checkpoints/v1.5/          frozen earlier snapshot with SHA256SUMS

pkg/                       TinyGo packages for the browser app
  proto/                   message vocabulary shared by the page and the worker
  link/                    postMessage channel shim: a Duplex across two wasm instances
  page/                    page-side domain: owns the document
  worker/                  worker-side domain: relay proxy, signatures, Nostr (empty)
cmd/                       entry points and the development server
  webpage/                 page wasm main
  webworker/               service-worker wasm main
  server/                  serves web/ with application/wasm
web/                       index.html, the two bootstraps, style.css, built wasm
```

Two annotated tags mark the documented checkpoints, so a hash in the
documentation can be checked out and verified rather than taken on trust:

```bash
git tag -l 'v1.*'
git checkout v1.5-regtest-prototype     # the sources in checkpoints/v1.5/
git checkout v1.9-independent-nodes     # docs/V1_9_TWO_HOST_INDEPENDENT_NODES.md
```

`checkpoints/v1.5/SHA256SUMS` lists the frozen files by relative path, so
verify it from inside that directory:

```bash
cd checkpoints/v1.5 && sha256sum -c SHA256SUMS
```

---

## Browser application

The repository also contains the browser application: two TinyGo wasm instances
and the shim that makes them behave like two domains of one runtime.

- **`web/page.wasm`** runs in the document and owns presentation: the vault, the swap view, the
  market book and the confirm dialogs.
- **`web/worker.wasm`** runs in a service Web Worker and owns the relay connection, the chain
  head (neutrino over the nostrino tunnel), the local wallet, the market operations and the
  swap engine, which is the same `pkg/swap` the CLI uses.
- **`pkg/link`** is the shim. The app is handed a `tinyspawn.Duplex`, exactly
  the type an in-instance peer would give it; behind that, `postMessage` and a
  JSON envelope carry the messages, and the two JavaScript bootstraps own only
  the transport.

The point of the split is that the page cannot block the worker and the worker
cannot reach into the page. Both are enforced structurally: different wasm
memories, different realms, and the only contract is the envelope and the two
hook names.

```bash
make            # build both wasm instances and copy the TinyGo loader
make server     # build the server binary with TinyGo
make serve      # build everything, then serve at http://127.0.0.1:8787/
make verify     # headless check: the page must render the worker's greeting
```

Everything is TinyGo: the two wasm modules and the server binary
(`bin/blake-swap-app`). The server serves `web/` with `application/wasm` and
`no-store`, so a rebuild is a refresh, and `-open` launches a browser.

A boot gate covers the app on first load. It lists the four things that have to
be true — the wasm loader, the page module, the worker module, and the link —
and it clears only when the worker's greeting has actually rendered, which
implies all four. The flags it waits on (`data-worker-ready`,
`data-hello-verified`) are set by the page domain from real protocol messages,
not by timers, and a 20-second deadline turns a silent hang into a stated
failure rather than an endless spinner.

`make verify` drives a real browser, clicks the re-ping control twice, and
asserts that the greeting rendered, the sequence reached three, the document
carries `data-hello-verified="true"`, and the boot gate cleared with its overlay
hidden. It writes `web/hello-screenshot.png` and `web/boot-screenshot.png` so
both states can be looked at.

The build is TinyGo-only; `go build ./...` on the host still works because the
wasm entry points carry a native stub, and `make test` covers the packages that
are not wasm-specific.

---

## Testing

Node-free unit suites run anywhere:

```bash
./scripts/test.sh --unit-only
```

The full suite covers all 65 test files, including the regtest
integration suites and the independent-implementation wire suites. The
regtest suites need two chain nodes; `scripts/test-nodes` starts a
disposable Bitcoin Core + Bitcoin Knots rig for them:

```bash
./scripts/test-nodes start       # start both regtest nodes and fund them
./scripts/test.sh                # everything runnable on this host
./scripts/test.sh --list         # list suites and prerequisites
./scripts/test.sh --with-nostr   # also run the public-relay suites
./scripts/test-nodes stop        # stop them again
```

A running rig is discovered automatically, so nothing needs exporting.
`scripts/coverage.sh` runs the same suites under coverage and reports
line and branch coverage for `src/`; `--fail-under 80` enforces the
project's coverage gate, which the current suite set meets.

`scripts/test-nodes` and `scripts/coverage.sh` document their own
options with `--help`.

CI (`.github/workflows/ci.yml`) does the same thing on a clean runner: it
installs the project with `pip install -e ".[dev,crypto]"` (the `crypto`
extra is what the NIP-44 suite's cipher checks need, and `--strict` makes
their absence a failure rather than a quietly uncovered feature), downloads
the pinned Bitcoin Core and Bitcoin Knots builds with their checksums, starts
the rig, **verifies the rig actually came up** (a runner exits 0 for a skipped
suite, so this is checked explicitly), runs the unit suites and the
documentation check with `--strict`, and then gates the full suite at
`--fail-under 80`. The public-relay suites never gate a merge.
`tests/packaging_tests.py` keeps the workflow, the packaging metadata and
`requirements.txt` from drifting apart — including that the workflow installs
every extra the suites use.

See `tests/README.md` for the suite inventory, prerequisites, and the
environment variables that override node discovery. The integration
harness fails closed with a clear diagnostic when its node prerequisites
are missing, and `test.sh` reports such suites as `SKIP` rather than
silently omitting them.

---

## Documentation

| Document | Contents |
|---|---|
| `docs/CONTEXT.md` | session handoff: architecture of both repositories, the swap flow, Nostr, StartOS, and known drift |
| `docs/MAINNET.md` | blake-for-btc mainnet opt-in, the checks that still apply, and how to move the preflight checkpoint |
| `docs/PROTOCOL.md` | roles, HTLC construction, timeout policy, state machine, security properties, recovery |
| `docs/WIRE_PROTOCOL.md` | transport bindings, every settlement and market message, validation rules, verification obligations |
| `docs/REGTEST_TWO_HOST.md` | step-by-step two-host reproduction, health checks, troubleshooting |
| `docs/PERFORMANCE_AND_RECOVERY.md` | why live coordination, historical recovery, and chain settlement are separated |
| `docs/ROADMAP.md` | known, scoped work that is not yet done, and what is deliberately deferred |
| `docs/KEY_RECOVERY.md` | recovering an HTLC after a wallet key loss: the recovery plan, the descriptor-import traps, and how to spend each branch |
| `docs/TWO_HEAD_DEMO.md` | one command for the two-head browser demo, what to click, and the proofs |
| `docs/PROTOCOL_V2.md` | the plan for expiring addressable message kinds and a backend that serves only filters: kinds, expiry, policy, migration |
| `docs/INTEROP.md` | what a second client has to implement to trade with this one: the five layers, the field lists, and the vector file that would prove it |
| `docs/BLOCKS_DEPLOYMENT.md` | where the block service runs, which peer forced each switch, and how a new host joins |
| `docs/INTEROP_PLAN.md` | what we take from Mostro and NIP-69, what we refuse and why |
| `docs/FILTER_CACHE.md` | publishing a chain's compact filters to the relay so a wallet can read them instead of asking the gateway block by block: measurements, wire format, sidecar, policy |
| `docs/FORK_SPLIT.md` | splitting one pre-fork coin into a Bitcoin coin and an XBT coin, so a tester funds both legs of a swap from one deposit |
| `docs/CHAIN_SNAPSHOTS.md` | per-chain snapshots, the wallet store in the vault backup, OPFS for the installed app, and the installable PWA |
| `docs/TWO_HEAD_TODOS.md` | the live todo spec for the two-head UI flow proof |
| `docs/TWO_HEAD_SIM.md` | the two-head local simulation: topology, head worker, wallet/UI plan, phases and acceptance |
| `docs/MEMPOOL_PROBE.md` | two-node mempool probe: signature types, shared inputs, and the other chain's verdict |
| `docs/MOXIE_SECURITY_CONFORMANCE.md` | portable C1-C47 security and economic conformance contract |
| `docs/IMPLEMENTATION_ADAPTER_PROTOCOL.md` | role-split implementation-adapter architecture |
| `docs/ADAPTER_WIRE_PROTOCOL.md` | language-neutral JSON subprocess adapter protocol |
| `docs/MOXIE_ADAPTER_HANDOFF.md` | Moxie cross-language implementation handoff and first milestone |
| `docs/PYTHON_REFERENCE_RELEASE.md` | Python reference release-candidate baseline: package facts, the installed-wheel proof, and where the remaining conformance claims live |
| `docs/GO_PORT_MAP.md` | analysis of the Python engine (control flow, types, state machine, decision table) and the Go/TinyGo package map that replaces it |
| `docs/GO_PARITY_MANIFEST.md` | generated ledger: every Python module, function group, command and suite, what replaces it in Go, and what is still pending |
| `docs/GO_VERIFICATION.md` | what has actually been run in the port — the Go suite, the WASM tests, the browser check, the byte-parity and cross-implementation results — and what is not done |
| `docs/WEB_CLIENT.md` | running the browser client: `make serve`, the wallet and proxy settings, the swap flow in each role, recovery, and what is not implemented |
| `docs/WALLET_REPOINT.md` | the method map for moving the swap's wallet operations to the local wallet: what is local, what stays on the node, what refuses, and the fork rule the BLAKE leg depends on |
| `docs/NEXT_PHASE.md` | the planned phase after the v2.1 client: its shape, its boundaries, and what it deliberately does not do |
| `tests/README.md` | test suite inventory, prerequisites, and node configuration |
| `CONTRIBUTOR_ORIENTATION.md` | orientation for new contributors |

---

## Security notes

This is experimental software and has not been audited. In particular:

- Nostr events are **plaintext** addressable events by default (kind 1 only as the
  migration twin). Amounts,
  timeouts, transaction IDs, and identities are publicly readable by
  anyone watching the relays. An optional NIP-44 mode
  (`BLAKE_SWAP_NOSTR_ENCRYPTION=nip44_v2`, enabled on both participants)
  encrypts settlement content; the `offer` necessarily stays plaintext,
  because it is first contact and the maker does not yet know the taker.
  See `docs/WIRE_PROTOCOL.md` §3.1a.
- The secret `S` is never transported. It is revealed only by Alice's
  confirmed Bitcoin claim and recovered by Bob only from that
  transaction's witness. The implementation asserts this at every
  publish and receive path.
- Chain state is always authoritative. A coordination message is an
  instruction to go and verify, never a fact.
- The implementation requires at least one confirmation before treating
  a spend as confirmed, and refuses to rebroadcast when a UTXO has
  disappeared but no confirmed spender can be found.

---

## Licence

MIT. See `LICENSE`.

The coordination transport is plaintext by default, and the default
posture is documented rather than assumed: the protocol does not depend
on transport confidentiality, because the secret `S` is never
transported and every fact taken from a message is re-verified against a
chain.

An optional NIP-44 v2 mode (`BLAKE_SWAP_NOSTR_ENCRYPTION=nip44_v2`)
encrypts settlement content as well, with a signed `encryption` tag and a
refusal in both directions: an encrypted participant refuses a plaintext
downgrade, and a plaintext participant refuses content it cannot read.
The `offer` stays plaintext, because it is first contact and NIP-44 is
pairwise by construction. The codec is verified against the official
NIP-44 test vectors.

**Do not use with valuable funds.**
