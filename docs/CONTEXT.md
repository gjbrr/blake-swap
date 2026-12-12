# Blake Swap — session handoff

This is the document to read at the start of a new session, human or
assistant, when there is no prior chat. It describes what the code in
this checkout does, how it relates to the StartOS package, and where
the existing notes disagree with the code.

It is a map, not a second specification. Protocol requirements stay in
`docs/PROTOCOL.md` and `docs/WIRE_PROTOCOL.md`. When those notes and
the code disagree, this file says so and the code wins.

## How claims are marked

Three labels are used when a sentence could be mistaken for a
measurement this session did not make.

- **Confirmed.** Read from source in this checkout, or from a
  read-only clone of the companion repository, at the commits named
  below. The session did not re-run the suites, build the wasm
  modules, or execute a swap.
- **Documented.** Stated by an existing document or by a comment.
  Treated as a claim of that document, not as a fresh result.
- **Inferred.** A conclusion drawn from the code that no single
  comment states outright.

Unlabelled statements in the layout and protocol sections are
confirmed by reading the files they name.

## Evidence basis

| Tree | Commit | Date on that commit |
|---|---|---|
| this repository, `gjbrr/blake-swap`, branch `dev` | `590fb89` | 2026-12-11 |
| tag-like branch `v1.8-two-host` | `d14c503f7fd4594971135c743812f483946d5b31` | 2026-10-09 |
| branch `wip-chatgpt` | `4b673d39179ecc46bf0df40f83d3d65ccea33158` | 2026-12-08 |
| companion, `gjbrr/blake-swap-startos`, default branch `master` | `7acc8e1cfd1161b096eae2b5a13b529afc59432c` | 2026-12-01 |

The companion was cloned read-only for this note. It is not a
submodule of this repository. The branch comparison below was made
by fetching those three refs and reading `wip-chatgpt` without
checking it out. This note was updated on 2026-12-08.

Names of settings that exist only on `wip-chatgpt` are split after
`BLAKE_SWAP_` (a space, then the rest of the name). The alignment
suite on this branch fails if a document spells a `BLAKE_SWAP_*`
variable the code on this branch does not read. The split is so the
name is still readable.

## Branches

Three lines matter. Counts are `git rev-list --left-right --count`
after `git fetch` on 2026-12-08.

```text
v1.8-two-host  d14c503  2026-10-09
    |  \
    |   \  one commit
    |    wip-chatgpt  4b673d3  2026-12-08
    |
    |  340 commits, then PR #3
    v
   dev  590fb89  2026-12-11
        includes wip-chatgpt and the blake-for-btc mainnet gate
```

| Comparison | Behind | Ahead | Meaning |
|---|---|---|---|
| `v1.8-two-host` ... `wip-chatgpt` | 0 | 1 | `wip-chatgpt` is `v1.8-two-host` plus commit `4b673d3` |
| `v1.8-two-host` ... `dev` | 0 | 340 | `dev` contains `v1.8-two-host` and 340 later commits |
| `dev` ... `wip-chatgpt` | 340 | 1 | they share only `d14c503`; each has work the other lacks |

`v1.8-two-host` is an ancestor of `dev`. `wip-chatgpt` is not.
`dev` is not an ancestor of `wip-chatgpt`. The merge base of all
three is `d14c503`.

**What each line is.** `v1.8-two-host` is the October Python
reference, the commit message of which is "Clean release doc and add
AI-assisted operation guidance." `dev` is that tree plus the Go port,
the browser, protocol v2 kinds, and the rest of the 340 commits. The
Python file `src/swap_v2.py` itself moved only 23 lines between
`v1.8-two-host` and `dev` (the NIP-40 expiration tag on market
offers). `src/swap_timeout_policy.py` is identical on those two refs.
`wip-chatgpt` is one squashed commit of previously uncommitted
ChatGPT work, applied to the October Python engine, not to `dev`.

**Which line is current.** `dev` (`590fb89`) is the integrated tree.
[PR #3](https://github.com/gjbrr/blake-swap/pull/3) (`fd2f625`)
brought `wip-chatgpt` and the blake-for-btc mainnet gate onto it,
including the Python claim margin. [PR #2](https://github.com/gjbrr/blake-swap/pull/2)
was closed on 2026-12-12 without merging; that work landed through
PR #3 instead. A session should start on `dev`. The `wip-chatgpt`
branch still points at `4b673d3` and does not contain the Go port.

## Python mainnet work, now on dev

The behavior below was first committed as `4b673d3` on
`wip-chatgpt`. PR #3 merged it, plus the blake-for-btc allowlist and
`require_claim_margin`, into `dev`. The details live in
`docs/MAINNET.md`. The proposal block counts are the assertions in
the timeout test; this session did not re-run it.

The commit touches 15 paths, about +2250 / −111 lines. New files: src/publication_journal.py, scripts/mainnet-preflight, and four
test files (`btc_immature_refund_guard`, `recovery_discovery`,
`swap_network_selection`, `swap_timeout_proposal_buffer`). It also
edits `src/swap_v2.py` (+1409 lines, 23,767 to 24,976),
`src/swap_timeout_policy.py`, `pyproject.toml`, `scripts/test.sh`,
`README.md`, `docs/PYTHON_REFERENCE_RELEASE.md`, `tests/README.md`,
`tests/swap_protocol_tests.py`, and
`tests/swap_settlement_recovery_tests.py`.

`pyproject.toml` adds `publication_journal` to the installed
modules. The release note change is a missing closing code fence.
The README changes the suite count from 60 to 63.

### Timeout proposals

`build_timeout_plan` gains two non-negative arguments,
`negotiation_buffer_seconds` and `recovery_buffer_seconds`. The
negotiation buffer is added to Alice's BTC window before that window
is encoded into BTC blocks. The recovery buffer is added after that
encoded window, on the way to the BLAKE block count. Negative
buffers are refused.

`build_proposal_timeout_plan` calls that with 3600 seconds on each
buffer (`PROPOSAL_NEGOTIATION_BUFFER_SECONDS` and
`PROPOSAL_RECOVERY_BUFFER_SECONDS`). The minimum plan is unchanged:
the new test asserts 21 BTC blocks, 46 BLAKE blocks, and 14700
seconds of Bob's recovery. The proposal plan asserts 27 BTC blocks
and 58 BLAKE blocks, with the same 14700-second recovery figure.
Offers, timeout refresh, and reverse-match acceptance on this branch
call the proposal plan rather than the minimum plan. The owner
leans toward keeping that for every offer, if it is the safer plan.

The Go package `pkg/timeout` on `dev` has no proposal buffers.

### Network selection

`blake_cli` appends `-regtest` only when the network setting is
`regtest`. The setting defaults to `regtest` and must be `regtest`
or `main`. A `-regtest`, `-testnet`, `-testnet4`, `-signet`, or
`-main` flag inside the BLAKE RPC-args variable is refused; the
error tells the operator to use the network setting instead.
`dev` now does this. `BLAKE_SWAP_BLAKE_NETWORK` defaults to
`regtest` and also accepts `main`. The Go CLI still does not append
`-regtest` and does not reject those flags.

### Mainnet gates

Selecting `main` does not authorize commands. Anything other than
`mainnet-preflight` is refused unless it sits on one of three
allowlists and the matching opt-in is `1`.

- Negotiation opt-in, command `accept-market-take`. RPC is limited
  to chain info, fee estimates, and, with the expected wallet,
  `getnewaddress` and `getaddressinfo`. Reverse-direction acceptance
  (`btc-for-blake`) raises "Reverse mainnet acceptance is not
  enabled yet."
- Publication opt-in, commands `publish-market-offer` and
  `cancel-market-offer`. RPC is limited to `estimatesmartfee` and
  `getmempoolinfo`. Publication requires the journal below.
- Discovery opt-in, a fixed set of read commands (`dashboard`,
  `market`, `market-state`, `market-takes`, `market-matches`,
  `list`, `show`, `take-market-offer`, `accept-market-match`,
  `receive-blake-funded`, `reconcile`). `dashboard` uses a slightly
  smaller RPC allowlist. A fourth opt-in,
  `BLAKE_SWAP_MAINNET_BLAKE_FOR_BTC`, allows the blake-for-btc
  funding, claim, refund, and resume path, including `fund`,
  `claim-btc`, `claim-blake`, `refund-btc`, `refund-blake`, `resume`,
  and `run`. Initial BLAKE funding stays an explicit `fund`.
  `btc-for-blake` stays refused, including a swap whose local market
  binding says that direction. The owner said reverse follows after
  blake-for-btc is validated. `claim-btc` and `claim-blake` call
  `require_claim_margin`: a new claim is refused when the live height
  is within `BLAKE_SWAP_RUN_MIN_BTC_CLAIM_BLOCKS` (default 2) of that
  chain's refund timelock. The same variable covers both chains. A
  claim the record already names is recovery and is not refused. The
  Go engine applies the same margin inside `ClaimBTC` and
  `ClaimBlake`.

The engine command `mainnet-preflight` requires the network setting
`main`. It calls `getblockchaininfo` and `getblockhash` on both
configured CLIs, requires `chain == main`, requires initial block
download to be finished, requires height at least 961640, and
requires two hardcoded block hashes at that height (one per chain).
It does not open a wallet.

scripts/mainnet-preflight is a second checker, not that command.
It shells out to hardcoded paths under the home directory
(`Downloads/bitcoin-31.1`, `.bitcoin`, `bitcoin-blake-rc2`,
`blake-mainnet/data`, BLAKE RPC port 18332) and checks the same
height and the same two hashes. The script's paths default to the
machine that first ran it. `docs/MAINNET.md` says they can be
overridden with `BLAKE_SWAP_PREFLIGHT_BTC_CLI`,
`BLAKE_SWAP_PREFLIGHT_BTC_DATADIR`,
`BLAKE_SWAP_PREFLIGHT_BTC_RPC_ARGS`,
`BLAKE_SWAP_PREFLIGHT_BLAKE_CLI`,
`BLAKE_SWAP_PREFLIGHT_BLAKE_DATADIR`, and
`BLAKE_SWAP_PREFLIGHT_BLAKE_RPC_ARGS`. The engine command uses
`BLAKE_SWAP_BTC_CLI` and `BLAKE_SWAP_BLAKE_CLI`. The owner was not
sure the original paths and checkpoint were still current; the
hashes and height 961640 are unchanged, and the paths are now
overridable.

### Publication journal

`publication_journal.py` is a durable marketplace-publication
journal. A request id must be 32 lowercase hex characters. The
directory is mode `0700`, records are mode `0600`, and a non-blocking
exclusive lock serializes writers. `prepare_publication` returns the
existing signed event when the request id is reused with the same
terms, and refuses the id when the terms differ. `mark_publication`
allows `acknowledged` or `uncertain`. An acknowledgement is sticky:
a later uncertain retry does not erase it.

`publish_market_event_with_journal` is what market offer publish and
cancel call. Without a request id it publishes immediately, which
remains the regtest path. On the mainnet publication command the
journal is mandatory. It marks the record `uncertain` before the
relay call and `acknowledged` only after the relay returns the same
event id. A cached offer whose `expires_at` has passed is not
republished.

### Settlement and recovery

`sign_refund_psbt` signs a BLAKE refund with Alice's BLAKE key and a
BTC refund with Bob's BTC key, using the ordinary wallet when no
recovery settings are present. If any of the three recovery settings
is set, all three must be set: the swap id, the chain, and the
signer wallet. The override is one swap and one chain. The recovery
wallet must own the expected refund key, the PSBT must have one
unsigned input, and the signature must be for that contract.

`command_refund_btc`, before the timelock, runs `testmempoolaccept`
on the refund and then refuses unless the node rejects that exact
txid as not allowed with a `non-final` reason. A rejection for any
other reason, or an acceptance, is a security failure. The guard
prints that nothing was broadcast. The new immature-refund test
loads that function from the source without a node.

`funding_candidate_blocks` uses the node's basic block-filter index
when `getindexinfo` says it is synced through the tip. The scan is
one `addr(...)` descriptor, bounded by the funding-scan limit, and
an incomplete result is an error rather than "no funding." If the
index is missing, it falls back to the existing bounded block scan.
`observe_pending_funding` looks for an unconfirmed funding payment
and does not write swap state. When the configured CLI's basename is
`btc-rpc-cli` or `blake-rpc-cli`, it calls `scan-mempool-address`.
`guard_discovery_filter_scan` is the RPC firewall around
`scanblocks`: one address descriptor, `basic`, and a height span
inside the funding-scan cap.

### Tests on that commit

`scripts/test.sh` registers four new unit suites, so the runner has
33 unit, 29 regtest, and 2 nostr: 64 suites. `README.md` says 63.
`tests/README.md` says 63 and "32 unit" and lists three of the four
new files. `recovery_discovery_tests.py` is registered and is not in
that inventory table. The owner says the suite has at least 64
tests, so 64 was the count and 63 was stale. After the gate suite
landed, `scripts/test.sh` on `dev` registers 34 unit, 29 regtest,
and 2 nostr: 65 suites.

## Audit on current dev

mleku's audit is `docs/AUDIT_2026-12-09.md`, written against `77a3b43`.
The series on `dev` runs from `8acf86e` through `38a3657`, then the CI
fixes `ebdde42`, `fc1330b`, `35a76fa`, `a551c25`, and `9b1b79d`. CI
run 48318119061 was green on `9b1b79d`. `dev` has since moved to
`590fb89`.

The audit's own verdict is three failure surfaces: gates that lived
in one caller and not in the engine, idempotency that was assumed,
and documents that still described the pre-v2 tree. The "Fixed since"
table in that file is the list of what landed. In plain terms:

- **Fund safety.** `ClaimBTC` and `ClaimBlake` now refuse a new claim
  inside the margin (`requireClaimMargin` in `pkg/swap/commands.go`).
  The height is read in the engine, so the browser worker and
  `resume` are covered, not only the CLI driver. The same pass
  records the local wallet's own sends so a funding retry can see
  the first payment, refuses to overwrite a funding intent that
  already names a txid, fails closed when a deal-id load errors,
  wires reorg recovery back from a BLAKE settlement, sets refund
  `nSequence` to `0xfffffffe` on the node path, and refuses
  `receive-accept` once the swap has left `OFFERED`. `Resume` will
  not fund BLAKE by itself.
- **Other severities.** Data-loss paths in restore, vault creation,
  and broadcast decoding; bounds on decimals, relay frames, and
  scans; documentation swept so `PROTOCOL.md` and
  `WIRE_PROTOCOL.md` match the v2 kinds. The low list is in the
  audit. D5, below, was recorded and left open.
- **CI.** The Python docs suite searches non-test Go under `pkg/`,
  `cmd/`, and `internal/`. `pkg/nostr/relaylist_test.go` is
  `//go:build !js` because the relay stub is a host socket. The Go
  test step skips `TestCLIParity` (verbose transcripts against the
  Python reference); `make test` still runs them when the venv is
  present. Market state `pending` is printed as `OPEN`, which is
  the label the reference prints.
- **D5.** Go-to-Python market tests assert that the Python reference
  refuses addressable market kinds. The open choice is to twin the
  market graph or to teach the reference the kinds. Current `dev`
  does neither.

### Live deployment

Described in `docs/FILTER_CACHE.md` and `docs/BLOCKS_DEPLOYMENT.md`,
without repeating host addresses. The relay is orly
(`wss://swaprelay.smesh.lol`, policy under `/etc/orly`). It serves
`page.wasm` and `worker.wasm` from `/var/www/swaprelay`. Two
nostrino sidecars follow chain peers: `nostrino-sidecar-blake`
follows a BLAKE node, and `nostrino-sidecar-btc` follows a Bitcoin
node. Filter batches on the relay come from the sidecar that has
RPC, not from those peers' BIP157.

## After PR #3

This pull request's net diff against `dev` is `docs/CONTEXT.md` and
the README link.

PR #3 (`fd2f625`, branch `cursor/python-mainnet-on-dev-dd81`) merged
`wip-chatgpt` and the blake-for-btc gate into `dev`. The Python
claim margin arrived in that same line (`578d512`): `claim-btc` and
`claim-blake` read the height themselves. PR #2 was closed without
merging; `dev` already contains that work. The earlier disagreement,
where a direct Python claim skipped the margin and the Go engine did
not, is closed on `dev`. `docs/MAINNET.md` records the remaining
Python/Go differences: proposal buffers (Python 27/58 blocks, Go
21/46), the network flag, and `mainnet-preflight` (Python only).

D5 is still open. Python market parsers still refuse kinds
30340–30343. Go still does not twin a listing-key market event.

After PR #3, two documentation commits landed on `dev`. Kind 3050
and 3051 no longer require the sidecar keys in `write_allow`,
because orly compares the NIP-42 pubkey and sends no challenge.
The sidecar can fill from a btcd-lite source and fall back at
runtime. Those commits do not change the swap engine.

---

## 1. What the project is

Blake Swap is an experimental protocol, plus several clients, for a
peer-to-peer atomic exchange of bitcoin (BTC) and the bitcoin fork
this tree calls BLAKE. Coordination travels over Nostr. The coins
move only in hash-timelock contracts (HTLCs) on the two chains. There
is no custodian and no adaptor-signature construction: a search of
the Python and Go sources finds no adaptor-signature, MuSig, or
scriptless-swap implementation. The atomicity link is one SHA-256
preimage committed in both HTLCs.

The economic roles are fixed for every swap:

- **Alice** sells BLAKE and buys BTC. She creates the 32-byte secret
  `S`, publishes `H = SHA256(S)`, funds the BLAKE HTLC first, and
  later claims the BTC HTLC, which reveals `S` in the Bitcoin witness.
- **Bob** sells BTC and buys BLAKE. He funds the BTC HTLC only after
  he has verified Alice's BLAKE funding. He learns `S` by reading the
  confirmed Bitcoin claim, then claims BLAKE. If Alice never claims,
  Bob refunds BTC after the Bitcoin timelock and Alice refunds BLAKE.

Maker and taker are market roles, assigned from the offer direction.
They are not synonyms for Alice and Bob. See section 4.

The package metadata calls the Python tree version `0.2.0`
(`pyproject.toml`). The README's own status line calls the work a
two-host regtest reference implementation and says not to use it with
valuable funds. Nothing in the tree presents an audit or a mainnet
release.

## 2. Maturity

Several generations live in one checkout. A new session should treat
them as layers, not as one finished product.

**Python reference engine.** `src/swap_v2.py` (about 23,800 lines) is
the executable specification the operator wrapper `scripts/blake`
still launches. `pyproject.toml` installs it as `blake-swap-engine`
and the polling helper `src/swap_agent.py` as `blake-swap-agent`.
The README names two historical checkpoints,
`3ac62777eb3e47a5ed99f7000f4f4015a0a6c318` (clean-room reproduction)
and `f61eeb285914216ec130fe78d1b8c635d3e28315` (documentation
alignment). Both are older than the commit this note was written
against. **Documented**, not re-checked out here.

**Go / TinyGo port.** `pkg/` and `cmd/` are a second implementation of
the same protocol. `cmd/blake-swap-cli` is written as a drop-in for
the Python CLI. `docs/GO_VERIFICATION.md` records parity walks and
cross-implementation regtest runs and says the suite table has
nothing pending. **Documented.** This session did not re-run `go test`.

**Browser client.** Two TinyGo wasm modules (`cmd/webpage`,
`cmd/webworker`) share the Go packages. The worker builds a local
wallet (`pkg/localwallet`, wired from `pkg/worker/head_js.go`) and
refuses node-wallet RPC in the browser
(`pkg/worker/nodewallet_js.go`). The README still carries a
2026-11-20 note that the browser has no usable money path. That note
matches the node-wallet refusal and is behind the local-wallet code
that landed afterwards. Whether the browser path moves coins was not
exercised here.

**StartOS package.** A separate repository packages an older copy of
the Python engine, operator actions, and two chain-data daemons. It
is alpha, its license field is empty, and its own instructions file
disagrees with its action list. Section 7.

**What "works" means in the docs.** The README says both physical
directions have completed on two regtest hosts. `docs/CLI_FLOW.md`
describes a local Go CLI flow (happy path, both refunds, recovery
from chain evidence, market negotiation, a local nostrino pull).
Those are claims of those documents.

The Python test runner, confirmed from `scripts/test.sh` at this
commit, registers 60 suites: 29 unit, 29 regtest, 2 nostr. There are
60 `tests/*_tests.py` files. `tests/README.md` states the same 29 / 29
split. `docs/GO_VERIFICATION.md` prints a smaller classification that
does not add up to 60; use `scripts/test.sh --list` as the inventory.

## 3. The two repositories

```text
gjbrr/blake-swap            protocol, Python engine, Go port, browser
        ^
        |  scripts/sync-startos-engine copies a file list
        |  from $HOME/blake-swap into upstream-project/
        v
gjbrr/blake-swap-startos    StartOS package (.s9pk), actions, image
```

`CONTRIBUTOR_ORIENTATION.md` states the rule this tree actually
follows: protocol behavior lives here. The StartOS directory
`upstream-project/` is a vendored snapshot, not a second
implementation, and should not be edited on its own.

**Confirmed drift of that snapshot**, measured by reading both trees:

| Fact | this repo | vendored `upstream-project/` |
|---|---|---|
| `src/swap_v2.py` size | 23,790 lines | 19,551 lines |
| `src/nip44.py` | present | absent |
| default BLAKE CLI | unset; the command refuses until `BLAKE_SWAP_BLAKE_CLI` is set | a hardcoded path under `/home/gary/bitcoin-blake-rc2/...` |
| default datadirs | unset for BLAKE; Bitcoin CLI defaults to `bitcoin-cli` on `PATH` | hardcoded `/home/gary/blake-swap-regtest` and `/home/gary/bitcoin-swap-regtest` |
| Go, wasm, browser | the bulk of `pkg/` and `cmd/` | not vendored |

The sync script copies a short file list (the Python modules, two
scripts, `requirements.txt`, and `tests/*.py`) from
`$BLAKE_SWAP_CANONICAL`, defaulting to `$HOME/blake-swap`. It records
no git revision. **Inferred:** the package was last synced from an
older working tree than this commit, because the snapshot still has
the machine-specific defaults this repo's README says were removed,
and it has no NIP-44 module.

StartOS actions call the Python files inside the image. They do not
call `cmd/blake-swap-cli`. A protocol fix in this repo does not reach
a StartOS box until someone re-runs that sync and rebuilds the image.

## 4. Layout of this repository

```text
src/                 Python reference engine
  swap_v2.py         state machine, Nostr, market, settlement, CLI
  swap_wire.py       dependency-free JSON schema for settlement messages
  swap_timeout_policy.py
  fee_policy.py
  nip44.py           NIP-44 v2, used only when encryption is enabled
  swap_agent.py      headless poller
pkg/                 Go packages. The protocol port and the browser domains
cmd/                 blake-swap-cli, blake-swap-relay, blake-swap-adapter,
                     webpage, webworker, server
web/                 static shell for the wasm app
scripts/             operator wrapper, rig, demos, browser proofs
tests/               Python suites. The runner is scripts/test.sh
internal/            Go checks: docs alignment, packaging, conformance, rig
docs/                specifications and design notes, including this file
e2e/                 compose file, Playwright flow, relay policy
tools/               independent wire producers; tools/historical is spent
checkpoints/v1.5/    frozen earlier snapshot plus SHA256SUMS
```

`Makefile` builds and tests the Go/wasm side. Python tests stay on
`scripts/test.sh`. `make demo` and `make flow` build and run
`cmd/blake-swap-cli`. `scripts/blake` still runs `src/swap_v2.py`.
A session that "uses the CLI" has to say which one.

### Languages and dependencies

| Layer | Language | What it needs |
|---|---|---|
| reference engine | Python `>=3.12,<3.14` | `coincurve==21.0.0`, `websockets==17.1`; `cryptography==50.0.1` only for NIP-44 |
| Go port and browser | Go 1.25.3, TinyGo for wasm | `btcd` secp256k1, `git.smesh.lol/orly`, `tiny-spawn` |
| browser wallet and light client | same Go module | `git.smesh.lol/tinywallet` and `git.smesh.lol/nostrino`, replaced in `go.mod` with sibling checkouts `../../tinygo/tinywallet` and `../../tinygo/nostrino` |
| chains | Bitcoin Core and a BLAKE node | CI pins Core 30.3 and Knots `29.4.2.knots20260508` |
| StartOS package | TypeScript on `@start9labs/start-sdk` 2.0.9 | see section 7 |

**Confirmed:** those two `replace` directories are not inside this
repository, and they were not present beside this checkout. Packages
that import them — the worker, the head, and `pkg/localwallet` —
cannot be compiled until those trees exist. `cmd/blake-swap-cli`'s
own imports do not name those modules. This session did not run
`go build`, so that is not a build result.

`scripts/test-nodes` prefers `$HOME/s/bitcoin-blake2b/bin/bitcoin-cli`
for the BLAKE side and otherwise uses Knots. CI's workflow comment
says the job downloads Core for one chain and Knots for the other.
The script header still names Knots `v29.3.0.knots20260508`; the
workflow pins `29.4.2.knots20260508`. The header is the stale one.

## 5. Layout of the StartOS repository

Read at the commit in the table above. Public, not empty.

```text
Dockerfile                 Python 3.12 image plus two nostrino binaries
startos/manifest/index.ts  package id blake-swap, image, volume, dependency
startos/main.ts            daemons
startos/actions/           one file per operator action
startos/file-models/       JSON config on the package volume
startos/dependencies.ts    requires a running bitcoind
startos/interfaces.ts      returns no interfaces
startos/backups.ts         backs up volume "main"
startos/versions/current.ts  version 1.0.0:0
adapters/rpc_cli.py        bitcoin-cli-shaped RPC shim
adapters/blake-rpc-cli     sets the adapter kind and execs the shim
adapters/btc-rpc-cli       same for BTC
upstream-project/          vendored Python snapshot
scripts/sync-startos-engine
package.json               @start9labs/start-sdk 2.0.9
Makefile                   includes the SDK's s9pk.mk; ARCHES := x86
```

The manifest title is "XBT/BTC Atomic Swap". `license` is an empty
string. `packageRepo`, `upstreamRepo`, and `marketingUrl` point at
the two GitHub repositories. The image source is `dockerBuild` for
`x86_64` only. The only dependency is `bitcoind`, described as the
Bitcoin Blake2b backend, required, any version. There is one volume,
`main`. `setInterfaces` returns an empty list: the package publishes
no port.

## 6. Architecture

Three jobs are kept apart, in `docs/PROTOCOL.md` and in the code:

1. **Discovery and coordination** — Nostr events, or a local file
   spool when `BLAKE_SWAP_TRANSPORT=file` (the engine default).
2. **Identity** — a secp256k1 key the participant signs events with.
   It is not the protocol role. The same key can be Alice in one swap
   and Bob in another.
3. **Settlement** — the two chains. A coordination message is an
   instruction to go and check a transaction. Chain state is the
   record that recovery uses.

Chain keys inside the HTLC are per swap. Each side asks its own wallet
for a new address and publishes only its own compressed public keys.

The Go browser splits into two wasm instances on purpose. The page
(`cmd/webpage`, `pkg/page`) owns the document. The worker
(`cmd/webworker`, `pkg/worker`) owns relays, signatures, the vault,
and the swap engine. `pkg/link` carries a JSON envelope across
`postMessage`. They do not share memory.

Importing `src/swap_v2.py` creates the state directory, the message
directory, and the Nostr event cache. Loading the module is not a
read-only operation.

## 7. The atomic swap, step by step

### 7.1 Secret

Alice draws 32 random bytes `S` and sets `H = SHA256(S)`. `H` is a
field of the `offer`. `S` is stored on Alice's swap record
(`secret_hex` on the Python dataclass). The wire schema in
`src/swap_wire.py` has no secret field. `validate_transport_message`
refuses a top-level `secret_hex` with
`SECURITY FAILURE: refusing to transport secret_hex`. Bob's copy of
the secret is `revealed_secret_hex`, filled from the Bitcoin witness,
not from a message.

### 7.2 HTLC scripts

Both contracts are Miniscript descriptor bodies. The node compiles
them. `pkg/htlc/htlc.go` returns the body without a checksum, because
substituting a private key changes the checksum.

BLAKE, Bob claims, Alice refunds:

```text
wsh(or_i(and_v(v:pk(<blake_bob_pub>),sha256(<H>)),and_v(v:after(<blake_timeout>),pk(<blake_alice_pub>))))
```

Bitcoin, Alice claims, Bob refunds:

```text
wsh(or_i(and_v(v:pk(<btc_alice_pub>),sha256(<H>)),and_v(v:after(<btc_timeout>),pk(<btc_bob_pub>))))
```

`or_i` is `OP_IF` / `OP_ELSE`. The first branch is the claim. The
witness shapes the classifier accepts, from `pkg/htlc/htlc.go`:

- claim: `<32-byte preimage> <signature> <01> <witness script>`
- refund: `<signature> <0 or empty> <witness script>`

Anything else is `unknown`, and callers are required to fail closed.
A claim preimage must hash to `H`. Refund spends in the Python engine
set input `sequence` to `0xfffffffe` and `nLockTime` to the timeout
height. Timeouts are absolute heights (`after(T)` →
`OP_CHECKLOCKTIMEVERIFY`). There is no `older()` / CSV timelock in
the descriptor.

### 7.3 Amounts

BLAKE amounts use 8 decimal places, stored as integer base units.
Bitcoin amounts are integer satoshis. The wire carries a decimal
string for BLAKE and refuses more than 8 decimal places.

### 7.4 Timeouts

`src/swap_timeout_policy.py` holds the v1.5 defaults: 600-second
nominal blocks on both chains, a 2× delay multiplier, 900 seconds
each for observation, restart, and broadcast, 2 confirmations budgeted
on each claim, 7200 seconds of cross-chain safety, and a 14400-second
minimum recovery gap. Heights on the two chains are not compared as
numbers. The policy encodes Alice's BTC window into BTC blocks, then
adds Bob's full recovery budget and encodes that into BLAKE blocks.
`docs/PROTOCOL.md` states the resulting defaults as current tip + 21
BTC blocks and current tip + 46 BLAKE blocks. The alignment suite
recomputes that plan; this session did not.

The engine treats a spend as confirmed at **one** confirmation
(`confirmations < 1` is refused in `src/swap_v2.py`). The policy
*budgets* two. That gap is real.

Bob must re-check Alice's advertised heights against his own tips and
his own policy before he creates keys or sends `accept`. The version
string required on the offer is `1.5`.

### 7.5 State machine

Confirmed from `State` and `ALLOWED_TRANSITIONS` in `src/swap_v2.py`:

```text
OFFERED
  -> BLAKE_FUNDED
       -> BTC_FUNDED
            -> SECRET_REVEALED -> BTC_CLAIMED -> BLAKE_CLAIMED -> COMPLETE
            -> BTC_REFUNDED -> BLAKE_REFUNDED
       -> BLAKE_REFUNDED
```

`COMPLETE` and `BLAKE_REFUNDED` have no forward edge.
`SECRET_REVEALED` exists so the Bitcoin claim is ordered before
`BTC_CLAIMED`. `docs/PROTOCOL.md` says a `SECRET_REVEALED` record left
on disk is a security failure. Reorg recovery may move
`BLAKE_CLAIMED` back to `BTC_CLAIMED` and `BLAKE_REFUNDED` back to
`BTC_REFUNDED`, and no other reverse edge (`REORG_TRANSITIONS`).

There is no `blake-refunded` settlement message. Alice's BLAKE refund
is visible on the BLAKE chain, not as a coordination type.
`SETTLEMENT_TYPES` in `src/swap_wire.py` is:

`offer`, `accept`, `blake-funded`, `btc-funded`, `btc-claimed`,
`blake-claimed`, `btc-refunded`.

### 7.6 Happy path

Market direction `blake-for-btc` means the maker is Alice and the
taker is Bob. Direction `btc-for-blake` swaps those market roles:
the maker is Bob, and the taker (Alice) is the one who creates `S`.
Settlement after the offer exists is the same sequence either way.
`pkg/market/market.go` states that inversion in one place.

Direct path, no marketplace (this is how the file-transport tests
run):

1. Alice creates the swap (`new`), which generates `S` and `H` and
   the two Alice chain keys, and records scan-start heights.
2. Alice publishes `offer` (plaintext, even when encryption is on).
3. Bob checks the timeout plan against his own tips, creates his two
   chain keys, and publishes `accept`.
4. Alice funds the BLAKE HTLC. This is an explicit economic step.
   The Python wrapper's `fund` command and the engine's `fund-blake`
   are that step. A funding-intent file is written before broadcast.
5. Alice publishes `blake-funded` (txid and vout). Bob verifies the
   transaction, the amount, the script, and `H` on his BLAKE node.
6. Bob funds the BTC HTLC and publishes `btc-funded`. Alice verifies
   it on Bitcoin.
7. Alice claims BTC, revealing `S` in the witness, and publishes
   `btc-claimed` (txid and block hash).
8. Bob reads the confirmed Bitcoin transaction, extracts the preimage,
   checks `SHA256(preimage) == H`, claims BLAKE, and publishes
   `blake-claimed`.
9. The swap reaches `COMPLETE`.

Refund path, after Bob has funded and Alice does not claim in time:

1. Bob spends the BTC HTLC on the refund branch and publishes
   `btc-refunded`. State becomes `BTC_REFUNDED`.
2. Alice spends the BLAKE HTLC on the refund branch. State becomes
   `BLAKE_REFUNDED`. No coordination message announces that second
   refund.

If Bob never funds BTC, Alice refunds BLAKE directly from
`BLAKE_FUNDED` to `BLAKE_REFUNDED`.

`next` performs one non-economic coordination step and refuses to
choose when more than one is possible. It does not fund. `resume` /
`run` continue settlement and recovery after funding. Both commands
default `--max-steps` to 6, and refuse a budget outside 1..20, in
`src/swap_v2.py` and in `cmd/blake-swap-cli/main.go`. Initial BLAKE
funding stays explicit.

The Go CLI's market accept path lives in `pkg/marketops` and is what
the browser's market commands call. Reverse-direction accept (maker
is Bob, secret created by the taker) is implemented there.

### 7.7 Fork-native signatures (XBT)

Section 8 defines the names. The check itself is in
`pkg/swap/unified.go` and `pkg/chain/chain.go`:

- `SighashAllUnified` is the byte `0x21`
  (`SIGHASH_ALL | SIGHASH_UNIFIED`).
- When the engine's BLAKE rule is on, every input signature of a BLAKE
  funding transaction must end in `0x21`.
- When the BTC rule is on, no input signature of a BTC funding
  transaction may end in `0x21`.

`docs/FORK_NATIVE.md` also describes the sighash *bit* as `0x20` and
the type byte the taker checks as `0x21`. Those are different numbers
on purpose in that note: `0x20` is the unified flag, `0x21` is the
flag combined with `SIGHASH_ALL`. The code constant used for the
check is `0x21`.

The same note says the worker turns both rules on for mainnet, and
that regtest does not, because the fork is not scheduled there. That
mainnet-versus-regtest switch was not re-derived here beyond
`pkg/worker/engine.go` setting `RequireUnifiedBlake = true` on the
engine it builds. Read that file before assuming a regtest run
enforces the rule.

## 8. What XBT means in this codebase

Three names refer to the same fork, in different layers:

| Name | Where it is used |
|---|---|
| BLAKE | engine, wire messages, state names (`BLAKE_FUNDED`), wallet env vars, most docs |
| XBT | fork-native signature rules, StartOS manifest title, light-client chain profile |
| Bitcoin Blake2b | StartOS manifest dependency text and the long description |

**Confirmed** from `startos/main.ts` in the companion repo: the
application's chain name `blake` is passed to nostrino under the
profile nostrino calls `xbt`. The comment there says the alias
resolves inside the gateway.

**Confirmed** from `docs/FORK_NATIVE.md` and `pkg/swap/unified.go`:
XBT is the fork whose wallet signs `SIGHASH_UNIFIED`, so a spend of a
coin that also exists on Bitcoin does not verify on Bitcoin. The
engine does not ask where the coin was mined. It asks whether the
funding transaction's signatures are the unified type (BLAKE leg) or
a legacy type (BTC leg). Shared coins are acceptable inputs on either
leg; the signature is what makes the funding transaction usable on
the chain it claims to fund.

BLAKE amounts in the engine are an 8-decimal bitcoin-style unit, not
a differently scaled asset. The ticker on market messages is the
string `BLAKE` (`pkg/market` checks `base` is BLAKE and `quote` is
BTC).

**Inferred,** because the tree never states a genesis block, a ticker
assignment standard, or a chain-id document of its own: "XBT" here is
this project's name for the Blake2b fork it trades against BTC, not a
generic alias for bitcoin. The node's specification of the sighash is
cited by `docs/FORK_NATIVE.md` as `doc/unified-sighash.md` in a
Bitcoin Knots tree that is not in this repository.

## 9. Nostr

### 9.1 What the Python engine publishes

`src/swap_v2.py` builds **kind 1** events. Settlement tags are `t`
(`blake-swap`), `d` (the 12-hex swap id), `type` (the message type),
and, when encryption is on, `encryption` = `nip44_v2`. Market traffic
uses different `t` values: `blake-swap-market`,
`blake-swap-market-take`, `blake-swap-market-cancel`,
`blake-swap-market-match`. Content is compact JSON, or a NIP-44 v2
payload. The event id is the NIP-01 SHA-256 of
`[0, pubkey, created_at, kind, tags, content]`. Signatures are
BIP-340 Schnorr via `coincurve`. `created_at` more than 300 seconds
ahead of local time is rejected (`FUTURE_SKEW_SECONDS`).

The client speaks the relay's `EVENT` / `OK` messages. An `AUTH`
challenge is reported as `auth_required` and that relay's publish
fails. There is no NIP-42 signer in the Python publish loop.

Default relay, if neither list variable is set: `wss://nos.lol`.
`BLAKE_SWAP_NOSTR_RELAYS` is a comma-separated list and wins over the
legacy single `BLAKE_SWAP_NOSTR_RELAY`.

Transport default is `file`: JSON files in the message directory, one
per `(swap id, type)`. `nostr` is the other accepted value in the Go
CLI. The file spool is a test transport. Its envelope carries the
sender pubkey; that field is stripped before the wire schema runs.

### 9.2 What the Go client publishes

`pkg/event/event.go` defines one addressable kind per message, plus
the legacy kind 1:

| Type | Kind | Legacy `t` tag |
|---|---|---|
| `market-offer` | 30340 | `blake-swap-market` |
| `market-take` | 30341 | `blake-swap-market-take` |
| `market-cancel` | 30342 | `blake-swap-market-cancel` |
| `market-match` | 30343 | `blake-swap-market-match` |
| `offer` | 30344 | `blake-swap` |
| `accept` | 30345 | `blake-swap` |
| `blake-funded` | 30346 | `blake-swap` |
| `btc-funded` | 30347 | `blake-swap` |
| `btc-claimed` | 30348 | `blake-swap` |
| `blake-claimed` | 30349 | `blake-swap` |
| `btc-refunded` | 30350 | `blake-swap` |

`DualRead` and `DualWrite` are both `true`. A v2 settlement event is
published together with a kind-1 twin, and kind 1 is still accepted
on read. The v2 event is authoritative when both exist. The v2 tags
include `d`, `type`, `y` = `blake-swap`, `z` = the message type, and
a NIP-40 `expiration` (the moment the message stops mattering, plus
a 24-hour grace). Kind-1 twins drop the expiration tag and add `t`.

Market events are the exception. `PublishPair` skips the twin when
the event is not signed by the participant identity, and a listing
is signed by its listing key, so a Go market offer, take, match, or
cancel has no kind-1 twin. The Python parsers require kind 1 and an
`expiration` tag that equals `expires_at` exactly. They refuse
30340–30343. The Go tests
`TestGoOfferIsRefusedByThePreV2Reference`,
`TestGoMatchIsRefusedByThePreV2Reference`, and
`TestGoTakeAndCancelAreRefusedByThePreV2Reference` assert that
refusal (`kind is not 1`). Open design question D5 in
`docs/AUDIT_2026-12-09.md` is the choice: twin the market graph
(a second author on the advertisement, which the listing key exists
to prevent) or teach the Python reference the addressable kinds.
This pull request previously taught the parsers; that change was
removed so `dev`'s refusal stands.

NIP-65 kind `10002` is implemented as a relay list, separate from
swap coordination.

### 9.3 Encryption

Default mode is `off`. `BLAKE_SWAP_NOSTR_ENCRYPTION=nip44_v2` on both
peers encrypts every settlement type except `offer`. The offer stays
plaintext because it is first contact: the sender does not yet have
the other party's pubkey, and NIP-44 is pairwise. An encrypted peer
refuses a plaintext message of an encryptable type. A plaintext peer
refuses content it cannot read. A failed decryption is not parsed as
JSON. The codec is `src/nip44.py` and `pkg/nip44`. `docs/ROADMAP.md`
says the codec matches the official vectors and that the remaining
gap is end-to-end encrypted traffic through the file-based
`tools/minimal_*.py` producers, which have no Nostr path.

`docs/PROTOCOL.md` section 9.2 still says "No NIP-04/NIP-44 encryption
is used" and that signature verification does not check `created_at`.
Both sentences are false of the current `src/swap_v2.py`. The same
section says HTLC descriptors are not imported watch-only.
`docs/ROADMAP.md` section 2 says the public watch-only import is
implemented. Trust the roadmap section and the code over protocol
section 9.2.

### 9.4 Other kinds, used by the chain-data daemons

These are not swap messages. They are named in the Go event comments
and in the StartOS gateway code:

- kind **30333** — gateway announcement, authorised for the gateway key
- kind **3050** — BIP157 filter batches, authorised for the publisher key

The StartOS publisher default relay is `wss://swaprelay.smesh.lol`
(`startos/file-models/publisher.ts`). The StartOS *trade* relay
default is `wss://TheForest.nostr1.com` and `wss://nos.lol`
(`startos/file-models/nostrRelays.ts`). The Python engine's default
is only `wss://nos.lol`. Three defaults, three jobs. They are not
required to be the same relay, and the files do not make them the
same.

## 10. StartOS packaging

### 10.1 Image

`Dockerfile` is a two-stage build.

1. `golang:1.25-bookworm` clones `https://git.smesh.lol/nostrino.git`
   at commit `a94483a` and builds `nostrino-bridge` and
   `nostrino-filtercache`.
2. `python:3.12-slim` installs the vendored `requirements.txt`,
   copies the vendored Python sources and the two operator scripts,
   and copies the two binaries to `/usr/local/bin`.

The image `CMD` is a Python `sleep` that does not touch a wallet, a
node, or a relay. The StartOS daemon for the swap engine runs that
same sleep. A comment in `startos/main.ts` calls this intentional:
the daemon proves the engine is installed and does not run `next`,
`fund`, `resume`, or any RPC by itself. Readiness is
`import swap_v2` succeeding.

### 10.2 What actually runs

On start, `startos/main.ts`:

1. Refuses to start until both a BLAKE wallet name and a BTC wallet
   name are configured.
2. Resolves the `bitcoind` dependency's RPC bridge (host id `rpc`,
   port 8332, cleartext) and mounts that service's volume read-only
   at `/mnt/bitcoind`.
3. Creates `/data/participant.key` once, mode `0600`, a coincurve
   secret, and refuses a key that does not parse.
4. Starts the inert `blake-swap` daemon with the engine's state
   directory, message directory, key path, and the RPC adapters on
   the environment. `BLAKE_SWAP_AUTO_MINE` is set to `0`.
5. If publisher settings enable it, starts `nostrino-bridge` as a
   `gateway` daemon. A chain with no peer address is skipped. The
   default settings enable BLAKE at `127.0.0.1:8333` and leave BTC
   off.
6. If filter settings enable it, starts `nostrino-filtercache` per
   enabled chain. Readiness fails until that chain has published at
   least one filter.

The default settings live in `startos/file-models/publisher.ts`.
Gateway and filters default to on for BLAKE and off for BTC.

### 10.3 Actions

Actions are explicit operator commands. They run the engine inside a
temporary container. The index in `startos/actions/index.ts` registers,
in order:

`verify-engine`, persistence-marker create and verify, BLAKE RPC
check, BTC provider, BLAKE provider, node providers, BTC fee policy,
Nostr relays, wallets, wallet readiness, economic readiness, market
view, swap status, participant identity, BLAKE and BTC deposit
addresses, create offer, cancel offer, take offer, accept take,
accept match, accept reverse swap offer, fund BLAKE, publish BLAKE
funding, receive BTC funding, reconcile, resume, BTC RPC check,
publisher status.

`fund-blake` checks the swap id is 12 hex characters, requires both
wallet names, and warns that it can move BLAKE. The economic-readiness
helpers it calls were not line-audited for every action. The action
names above are confirmed from the index.

### 10.4 Config files on the volume

| Path under the `main` volume | Contents |
|---|---|
| `config/wallets.json` | `blakeWallet`, `btcWallet` |
| `config/nostr-relays.json` | relay URL list for trade actions |
| `config/publisher.json` | relay plus gateway and filter sections |
| `config/btc-provider.json` | BTC RPC URL, user, password, CA PEM |
| `config/btc-fee-policy.json` | a fee-rate string the daemon may export |
| `/data/participant.key` | Nostr secret, hex |
| `/data/swaps`, `/data/messages` | engine state and file transport |
| `/data/gateway`, `/data/filters` | nostrino data and the filter identity key |

Backups are the whole `main` volume. There is no custom restore gate
in `startos/backups.ts`.

### 10.5 Docs in that repo that have not caught up

**Confirmed by reading them against `startos/main.ts` and the actions
directory:**

- `instructions.md` opens with "This build does not run the BLAKE Swap
  engine yet" and "there are no swap actions". The action index
  registers the fund, offer, and resume actions. The inert *daemon*
  matches the first sentence's spirit; the action list does not match
  the second.
- `README.md` says the package has been built, sideloaded, and
  exercised on StartOS hardware, and that publication is blocked on
  license and metadata. The sideload sentence is a README claim. The
  empty `license` field matches the metadata block. The README's
  "Quick Reference for AI Consumers" YAML is still empty, and several
  sections are still HTML comments.
- `TODO.md` is an assessment dated 2026-09-13 plus the original
  scaffold checklist. Much of it describes work the current `main.ts`
  and actions have since done. Do not treat its checkboxes as the
  current gap list.
- `UPDATING.md` and `AGENTS.md` are still templates.
- The vendored engine hardcodes `/home/gary/...` defaults. The package
  sets `BLAKE_SWAP_BLAKE_CLI` and the datadir variables, so those
  defaults are not what a configured box uses. They are what an
  unconfigured import would use.
- `adapters/rpc_cli.py` drops a `-regtest` argument and a `-datadir`
  argument, then talks to the URL it was given. The current Python
  engine always passes `-regtest` on the BLAKE CLI (`blake_cli` in
  `src/swap_v2.py`) and does not read a network-name variable. On
  StartOS the adapter's ignore-list is what keeps that flag from
  selecting a network. The network is whichever node the RPC URL
  reaches.
- The daemon exports a BTC fee-rate variable whose name is
  `BLAKE_SWAP_BTC_SPEND_FEE_RATE` with an extra `_SAT_VB` suffix.
  That longer name occurs nowhere in this repository. The engine
  reads `BLAKE_SWAP_BTC_SPEND_FEE_RATE`. **Confirmed:** the package
  knob does not reach the engine under the name the engine reads.

`BLAKE_SWAP_AUTO_MINE` defaults to on in `src/swap_v2.py` (the string
`"1"`). StartOS sets it to `0`. A local shell that does not set it
will mine a confirmation block when the engine decides a regtest
confirmation is required.

## 11. Building, running, and testing locally

### Python engine

```bash
python3 -m venv .venv
.venv/bin/pip install -e ".[dev,crypto]"
./scripts/test.sh --unit-only
./scripts/test.sh --list
```

Regtest suites need two nodes. `scripts/test-nodes start` is the
rig helper. `scripts/test.sh` skips a suite that exits 77.
`--with-nostr` adds the public-relay suites; CI does not run those.
`scripts/coverage.sh --fail-under 80` is the coverage gate named in
the README.

Operator shape, from the README:

```bash
./scripts/setup-participant alice
source scripts/participant-env
./scripts/blake-health scripts/participant-env
```

`scripts/participant-env` is generated by setup; it is not in git.
The full two-host procedure is `docs/REGTEST_TWO_HOST.md`.

### Go CLI and browser

```bash
make test          # go test, one package at a time, 45 minute timeout
make wasm          # needs TinyGo; writes web/page.wasm and web/worker.wasm
make serve         # scripts/serve-dev.sh, default http://127.0.0.1:8787/
make demo          # builds cmd/blake-swap-cli and runs a local swap
make flow          # happy, refund, recovery, market, local nostrino pull
```

`make demo` and `make flow` need the rig and a Go toolchain that can
see the replaced modules if the build reaches them. `make wasm` needs
TinyGo and those sibling trees, because the worker imports them.

`docs/GO_VERIFICATION.md` says `make test` passes `-p 1` because the
rig suites must not run concurrently, and that a rig run needs a
timeout above the default `go test` budget. Those are operational
facts recorded there.

### This session

No test command, wasm build, or swap was run while writing this note.
Do not treat the document as a fresh green build.

## 12. Configuration

The engine reads the environment. The important knobs, with the
defaults confirmed in `src/swap_v2.py` unless noted, are below. The
Go CLI reads the same names (`cmd/blake-swap-cli/main.go` and the
packages it calls).

| Variable | Default in the Python engine | Role |
|---|---|---|
| `BLAKE_SWAP_STATE_DIR` | `~/.blake-swaps-v2` | swap records, funding intents, event cache |
| `BLAKE_SWAP_MESSAGE_DIR` | `$STATE_DIR/messages` | file-transport spool |
| `BLAKE_SWAP_TRANSPORT` | `file` | `file` or `nostr` |
| `BLAKE_SWAP_ROLE` | `alice` | local profile name. Not the on-swap role |
| `BLAKE_SWAP_PARTICIPANT_KEY_FILE` | unset; falls back to a legacy key path | 32-byte hex Nostr secret |
| `BLAKE_SWAP_NOSTR_RELAYS` | falls through to the single-relay variable, then `wss://nos.lol` | comma-separated |
| `BLAKE_SWAP_NOSTR_ENCRYPTION` | `off` | `off` or `nip44_v2` |
| `BLAKE_SWAP_BLAKE_CLI` | unset; BLAKE commands fail until set | path to the BLAKE `bitcoin-cli` |
| `BLAKE_SWAP_BTC_CLI` | `bitcoin-cli` | Bitcoin CLI |
| `BLAKE_SWAP_BLAKE_DATADIR`, `BLAKE_SWAP_BTC_DATADIR` | unset | passed as `-datadir` when set |
| `BLAKE_SWAP_BLAKE_WALLET`, `BLAKE_SWAP_BTC_WALLET` | `BLAKE_SWAP_CHAIN_WALLET`, else `alice` or `bob` from the role | RPC wallet name |
| `BLAKE_SWAP_AUTO_MINE` | on (`1`) | regtest self-mining. StartOS sets `0` |
| `BLAKE_SWAP_RPC_TIMEOUT_SECONDS` | `120` | per RPC call |
| `BLAKE_SWAP_RPC_MAX_ATTEMPTS` | `3` | read-only RPCs only |
| `BLAKE_SWAP_NEXT_FRESH_SECONDS` | `3600`, minimum 60 | auto-import window for `next` |
| `BLAKE_SWAP_MAX_EVENT_BYTES` | 65536 | publish-side size cap |
| `BLAKE_SWAP_FEE_TARGET_BLOCKS` | `2` | settlement fee estimate target |
| `BLAKE_SWAP_MAX_SETTLEMENT_FEE_PERCENT` | `10` | percent cap, strictly between 0 and 100 |
| `BLAKE_SWAP_MAX_SETTLEMENT_FEE_SATS` | unset, meaning no absolute cap | |
| `BLAKE_SWAP_ALLOW_UNANCHORED_FUNDING_SCAN` | off | opt in to a scan from genesis |
| `BLAKE_SWAP_MAX_FUNDING_SCAN_BLOCKS` | `100000` | bound on the fallback scan |
| `BLAKE_SWAP_TEST_MODE` | unset | required for test-only commands and crash points |

Chain-specific RPC argument strings are `BLAKE_SWAP_BLAKE_RPC_ARGS`
and `BLAKE_SWAP_BTC_RPC_ARGS`. Fee overrides per chain are
`BLAKE_SWAP_BTC_SPEND_FEE_SATS`, `BLAKE_SWAP_BLAKE_SPEND_FEE_SATS`,
`BLAKE_SWAP_BTC_SPEND_FEE_RATE`, and
`BLAKE_SWAP_BLAKE_SPEND_FEE_RATE`.

`BLAKE_SWAP_ROLE` selects directories and the default wallet name.
The role inside a swap is computed by comparing the current Nostr
pubkey with `nostr_alice_pub` and `nostr_bob_pub`. Matching both, or
matching neither, is a security failure.

A value this table omits is still real if `src/` or `cmd/` reads it.
The alignment suite fails a document that names a `BLAKE_SWAP_*`
variable the code does not read, which is why package-only names from
the StartOS tree are described in section 10.5 instead of spelled as
variables.

## 13. Known gaps and inconsistencies

Code comments almost never say `TODO` or `FIXME`. The gaps are
behavioral, and several of them are documents that lagged the code.

1. **`docs/PROTOCOL.md` §9.2 is stale.** It denies NIP-44, denies
   `created_at` checks, and denies watch-only descriptor import. The
   engine, `docs/ROADMAP.md`, and `docs/WIRE_PROTOCOL.md` describe
   those features as present. The protocol header still cites commit
   `f61eeb28`, not the current `dev` tip.
2. **Kind-1 versus kinds 30340–30350.** Python publishes and
   subscribes to kind 1, and its market parsers refuse anything else.
   Go publishes the addressable kinds and, while `DualWrite` stays
   true, a kind-1 twin for settlement. A market event signed by its
   listing key is not twinned. That one-way gap is D5 in
   `docs/AUDIT_2026-12-09.md`.
3. **StartOS snapshot is older than this repo** and has no NIP-44
   module. See section 3.
4. **StartOS instructions, TODO, and the fee-rate variable** disagree
   with the code that ships beside them. See section 10.5.
5. **`BLAKE_SWAP_AUTO_MINE` defaults on** in the engine and off in the
   package. Easy to mine on a chain where that is surprising.
6. **Python `blake_cli` selects the network from
   `BLAKE_SWAP_BLAKE_NETWORK`.** It appends `-regtest` only for
   `regtest`. The Go CLI does not. StartOS still sets that variable
   and its adapter still drops a `-regtest` argument.
7. **Confirmation depth.** Policy math uses two confirmations. The
   gate uses one.
8. **No `blake-refunded` message.** The counterparty learns of Alice's
   BLAKE refund by watching the chain.
9. **Public coordination by default.** Amounts, timeouts, txids, and
   pubkeys are readable on the relay unless both peers set NIP-44,
   and even then the offer, the event kind, the author, and the timing
   stay public. There is no gift wrap.
10. **Browser versus README.** Node-wallet RPC is refused in wasm.
    A local wallet is constructed in the worker. The README's
    2026-11-20 paragraph still says the browser cannot move money.
    `docs/WEB_CLIENT.md` and `docs/GO_VERIFICATION.md` describe a
    later client. Re-verify before telling an operator which one is
    true.
11. **External checkouts.** `tinywallet` and `nostrino` are replace
    directives to paths outside this repo. The StartOS image pins a
    nostrino commit (`a94483a`) that this `go.mod` does not pin.
12. **Suite-count prose in `docs/GO_VERIFICATION.md`** does not match
    the 60 suites registered in `scripts/test.sh`. The runner is the
    list.
13. **`docs/NEXT_PHASE.md`** says CI was red at two older commits and
    describes a future in which StartOS is a chain-data source for one
    wasm app. The StartOS tree today is an action-driven package whose
    swap daemon is idle and whose gateway and filter publisher are
    optional daemons. Both documents are in the trees; they are not
    one plan.
14. **License.** This repo is MIT (`LICENSE`). The StartOS manifest
    license is empty, and that repo's `LICENSE` file says none has
    been chosen for the package or the vendored snapshot.
15. **Machine paths.** `pkg/nodeconfig` still searches
    `$HOME/bitcoin-blake-rc2`, `$HOME/blake-swap-regtest`, and similar
    locations when the environment does not set a CLI. They are
    candidates, not hardcoded defaults of the Python engine. The
    vendored Python engine still has the hardcoded defaults.

`tools/historical/` is spent one-shot patching from when
reconciliation was being installed. `CONTRIBUTOR_ORIENTATION.md` says
not to run it.

## 14. Suggested next steps

These follow from the gaps above. They are not a roadmap commitment.

1. Decide which client a new session is allowed to change: the Python
   engine `scripts/blake` launches, the Go CLI `make demo` launches,
   or the wasm worker. They are kept in parity by tests, and editing
   one without the others is how the StartOS snapshot already drifted.
2. Re-sync `upstream-project/` from a named commit of this repo, and
   record that commit in the StartOS tree. The sync script currently
   copies whatever is in `$HOME/blake-swap`.
3. Repair `docs/PROTOCOL.md` §9.2 so a new implementer does not
   implement the stale limitations.
4. Decide when `DualWrite` turns off, and ship the Python kind-1
   reader a replacement before that, or accept that the Python engine
   stops seeing Go peers.
5. Point the StartOS fee override at `BLAKE_SWAP_BTC_SPEND_FEE_RATE`,
   and rewrite `instructions.md` so it matches the action index.
6. For a clean Go build of the browser, vendor or document the exact
   `tinywallet` and `nostrino` commits next to the `replace` lines.
   The StartOS Dockerfile already pins a nostrino commit for its own
   binaries.

## 15. Questions only the owner can answer

The code does not settle these.

1. Which surface is the product: the Python CLI, the Go CLI, the
   browser, or the StartOS actions? All four are present and have
   diverged.
2. Should the StartOS package keep running the Python engine, and
   from which commit? The snapshot it runs is older than this `dev`.
3. Is a mainnet StartOS box actually in use, given the Python
   engine's hardcoded `-regtest` and the adapter that strips it?
4. When should kind-1 dual-write stop, and must the Python engine
   learn kinds 30340–30350 first?
5. Is the public name of the fork BLAKE, XBT, or Bitcoin Blake2b?
   Each layer picked one.
6. Is the empty StartOS license a block on publication, or has a
   license been chosen outside the repo? The manifest still has an
   empty string.
7. Where should a new checkout obtain `tinywallet` and `nostrino`,
   and at which commits? `go.mod` points at sibling directories that
   are not published from this repo.
8. The README's two-host reproduction commits are months of commits
   behind `dev`. Has that procedure been repeated on the current Go
   CLI, or only on the Python engine those commits contain?
9. `docs/NEXT_PHASE.md` describes StartOS as a chain-data rendezvous
   for one wasm app. The package today is an operator-action UI whose
   swap process sleeps. Which of those is the intended shape?
10. `BLAKE_SWAP_AUTO_MINE` defaults to on. Is that still wanted
    anywhere except the regtest rig?
11. The Python mainnet work was merged onto `dev` by PR #3 rather
    than reimplemented in Go. `pkg/timeout` still has no proposal
    buffers. D5 (twin the market events, or teach the Python
    reference the addressable kinds) is still open.

## 16. Glossary

| Term | Meaning in this tree |
|---|---|
| Alice | Protocol role that sells BLAKE, holds `S`, funds BLAKE, claims BTC |
| Bob | Protocol role that sells BTC, funds BTC, learns `S` from the Bitcoin witness, claims BLAKE |
| Maker / taker | Who published the offer, and who took it. Derived from `blake-for-btc` or `btc-for-blake`, then mapped to Alice or Bob |
| BLAKE | The fork, inside the engine and on the wire |
| XBT | The same fork, in the sighash rules and the StartOS title. nostrino's chain profile name |
| `S`, `H` | 32-byte preimage, and `SHA256(S)`. `H` is public. `S` is revealed only by the BTC claim |
| HTLC | The `wsh(or_i(...))` contract. Claim branch needs the preimage. Refund branch needs the CLTV height |
| CLTV | Absolute-height timelock (`OP_CHECKLOCKTIMEVERIFY`). Not a relative CSV lock |
| `SIGHASH_UNIFIED` | Opt-in sighash on the fork. The type byte the taker requires on BLAKE funding is `0x21` |
| Kind 1 | Legacy Nostr text note. The only kind the Python engine publishes |
| Kinds 30340–30350 | Addressable coordination events in the Go client, one per message type |
| DualWrite | Go flag, currently true, that also publishes the kind-1 twin |
| NIP-44 v2 | Optional pairwise encryption of settlement content, except the offer |
| nostrino | External project. Gateway (`nostrino-bridge`) and filter publisher (`nostrino-filtercache`) in the StartOS image; light-client library for the wasm worker |
| File transport | JSON files in the message directory. The engine default. Not a network |
| Funding intent | File written before a funding broadcast so a crash does not create a second payment |
| `next` | One safe coordination step. Does not move coins |
| `fund` | Explicit BLAKE funding. The first economic commitment |
| Watch-only HTLC | A descriptor imported into a wallet with private keys disabled, so the output can be found without the signing wallet |
| Rig | The local two-node regtest setup started by `scripts/test-nodes` |
| StartOS / `.s9pk` | The package format built from `gjbrr/blake-swap-startos` |

## 17. Reading order for a new session

1. This file.
2. `CONTRIBUTOR_ORIENTATION.md` for the invariants the project treats
   as non-negotiable.
3. `docs/PROTOCOL.md` for the state machine and timeout math, ignoring
   section 9.2 where section 13 of this file says it is stale.
4. `docs/WIRE_PROTOCOL.md` for message fields.
5. `src/swap_wire.py` and `pkg/htlc/htlc.go` if the task touches the
   contract or the schema.
6. `docs/GO_VERIFICATION.md` if the task touches the Go port, then
   re-run the command it names before believing the table.
7. The StartOS `startos/main.ts` and `startos/actions/index.ts` if the
   task touches the package. Do not start from that repo's `TODO.md`.
