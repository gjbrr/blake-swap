# Mainnet, blake-for-btc only

Mainnet is still experimental and unaudited. Use an amount you can afford
to lose. `btc-for-blake` stays disabled.

Network selection does not authorize a command. Each allowlist has its
own opt-in, and the value must be the character `1`.

| Opt-in | What it allows |
|---|---|
| `BLAKE_SWAP_MAINNET_DISCOVERY` | read-only market and swap views, `take-market-offer`, `accept-market-match`, `receive-blake-funded`, `reconcile` |
| `BLAKE_SWAP_MAINNET_PUBLICATION` | `publish-market-offer` and `cancel-market-offer`, and only with a publication journal |
| `BLAKE_SWAP_MAINNET_NEGOTIATION` | `accept-market-take` |
| `BLAKE_SWAP_MAINNET_BLAKE_FOR_BTC` | the blake-for-btc funding, claim, refund, and resume path |

Set `BLAKE_SWAP_BLAKE_NETWORK=main`. Leaving `BLAKE_SWAP_AUTO_MINE` unset
does not mine on mainnet. Setting it to `1` is refused before a
broadcast. Regtest still defaults to mining one confirmation.

```bash
export BLAKE_SWAP_BLAKE_NETWORK=main
export BLAKE_SWAP_AUTO_MINE=0
export BLAKE_SWAP_MAINNET_DISCOVERY=1
export BLAKE_SWAP_MAINNET_PUBLICATION=1
export BLAKE_SWAP_MAINNET_NEGOTIATION=1
export BLAKE_SWAP_MAINNET_BLAKE_FOR_BTC=1
```

Run `mainnet-preflight` (the engine command, and `scripts/mainnet-preflight`)
before any of those commands. Publication on mainnet still requires
`--request-id` and `--journal-dir`.

With the blake-for-btc opt-in, the engine will run `next`, `accept-take`,
`accept-match`, `fund`, `fund-blake`, `fund-btc`, `claim-btc`,
`claim-blake`, `refund-blake`, `refund-btc`, `resume`, `resume-all`,
`run`, and the verify, sync, watch, recovery, and settlement-announcement
commands that path uses. `resume` still does not perform the initial
BLAKE funding; `fund` stays explicit.

These commands stay refused on mainnet even with every opt-in set:
`accept-reverse-market-match`, `accept-reverse-swap-offer`, and
`publish-market-offer --direction btc-for-blake`. A local swap whose
market binding says `btc-for-blake` is refused at fund, claim, refund,
and resume. `next` and `accept-match` can see a reverse match and then
stop with the same refusal.

## Safety checks that still apply

- The preflight checkers require chain `main`, initial block download
  finished, and the checkpoint hash at height 961640.
- Marketplace publication goes through the publication journal. An
  acknowledgement is sticky, and a changed request is refused.
- An early Bitcoin refund is shown to `testmempoolaccept` and refused
  unless the node rejects that exact transaction as `non-final`. Nothing
  is broadcast in that case.
- A recovery signer is used only when the swap id, chain, and wallet are
  all set, and only when that wallet owns the refund key on that one swap.
- A basic-filter funding scan that is incomplete is an error. The scan
  stays one address descriptor inside the funding-scan cap.
- Opted-in settlement RPC is an allowlist. `generatetoaddress` is not on
  it. `sendtoaddress` is accepted only for the configured wallet on that
  chain.

## Timeout buffers

Policy-derived offers already include both proposal buffers, on every
such offer: one hour added to Alice's Bitcoin window before it is
encoded into blocks, and one hour added to Bob's recovery before the
BLAKE window. That is `new` with no explicit heights, `refresh-timeouts`,
accepting a blake-for-btc take, and importing a reverse match (regtest
only; mainnet refuses the reverse import). Bob still checks the minimum
plan, without those extra hours, and refuses a shorter offer. Explicit
`--btc-timeout` and `--blake-timeout` are a regtest override and are not
padded again.

## Limits to know before spending

The engine treats one confirmation as confirmed. The timeout policy
budgets for two confirmations on each claim and does not enforce that
depth. A reorg can still unconfirm a funding or a claim that this code
has already acted on.

`claim-btc` and `claim-blake` read the current chain height themselves
and refuse a new claim when that height is within
`BLAKE_SWAP_RUN_MIN_BTC_CLAIM_BLOCKS` of the refund timelock (default
2). The same variable and default cover both chains. The Go engine does
the same and has no separate BLAKE name, so this one is not given a
second name here. Exactly that many blocks remaining is refused
(`height >= timeout - margin`). A claim the record already names is
recovery and is not refused, because the preimage is already public.
`run` and `resume` apply the same margin before an automatic Bitcoin
claim, and the claim function checks again. This holds on regtest as
well as mainnet: a direct claim near the timelock now stops.

## Checkpoint

`scripts/mainnet-preflight` and the engine command `mainnet-preflight`
both pin height 961640 and one block hash per chain. The script's paths
default to the operator machine that first ran it. Override them with
`BLAKE_SWAP_PREFLIGHT_BTC_CLI`, `BLAKE_SWAP_PREFLIGHT_BTC_DATADIR`,
`BLAKE_SWAP_PREFLIGHT_BTC_RPC_ARGS`, `BLAKE_SWAP_PREFLIGHT_BLAKE_CLI`,
`BLAKE_SWAP_PREFLIGHT_BLAKE_DATADIR`, and
`BLAKE_SWAP_PREFLIGHT_BLAKE_RPC_ARGS`. The engine command uses
`BLAKE_SWAP_BTC_CLI` and `BLAKE_SWAP_BLAKE_CLI` instead.

To move the checkpoint, pick a buried height both nodes have passed,
record `getblockhash` on each chain, and replace the height and both
hashes in `scripts/mainnet-preflight` and in `command_mainnet_preflight`
in `src/swap_v2.py`. The two copies must stay the same. The checkpoint
is not an environment variable.

## Differences from the Go engine

These are the places the two engines do not do the same thing. The Go
behavior is left as it is.

- **Proposal buffers.** Python offers use the buffered plan in
  `docs/PROTOCOL.md` §5.8 (27 Bitcoin blocks and 58 BLAKE blocks with
  the default policy). `BuildPlan` in `pkg/timeout` has no buffers and
  still offers 21 and 46. Each Bob accepts any offer that meets his
  minimum, so the two offers interoperate. Explicit timeout heights
  are not padded on either engine.
- **Claim margin.** Both engines read
  `BLAKE_SWAP_RUN_MIN_BTC_CLAIM_BLOCKS` (default 2, and a value below 1
  is refused) and apply it to a new claim on either chain. The boundary
  is the same: `height >= timeout - margin` is refused. A claim the
  live record already names is recovery and is not refused. After a
  BLAKE reorg, Python also treats `blake_reorg_claim_txid` as a named
  claim and skips the margin. Go applies the margin whenever the live
  claim id is empty, which is the state that reorg leaves behind.
- **Network flag.** Python's `blake_cli` appends `-regtest` only when
  `BLAKE_SWAP_BLAKE_NETWORK` is `regtest` (the default) and refuses
  `-regtest`, `-testnet`, `-testnet4`, `-signet`, or `-main` inside
  `BLAKE_SWAP_BLAKE_RPC_ARGS`. The Go client does not append `-regtest`
  and does not reject those flags. It uses the configured CLI and
  datadir.
- **`mainnet-preflight`.** The engine command and
  `scripts/mainnet-preflight` are Python. The Go CLI does not dispatch
  `mainnet-preflight`.
