# Mempool probe

`scripts/mempool-probe` reads both nodes' mempools and reports the cross-chain
signature differential. It needs no wallet and neither node needs `txindex`
for mempool transactions.

## Run

Mainnet defaults are the two local nodes:

```text
scripts/mempool-probe
scripts/mempool-probe --json
scripts/mempool-probe --timeout 300
```

The local regtest rig:

```text
scripts/mempool-probe --rig ~/.blake-swap-test/rig-env.json
```

Explicit nodes:

```text
scripts/mempool-probe \
  --xbt-cli /home/mleku/s/bitcoin-blake2b/bin/bitcoin-cli --xbt-datadir /home/mleku/.bitcoin \
  --btc-cli /home/mleku/s/bitcoin-core-29/bin/bitcoin-cli --btc-datadir /home/mleku/.bitcoin-core
```

Environment variables are also read: `BLAKE_SWAP_XBT_CLI`/`BLAKE_SWAP_BLAKE_CLI`,
`BLAKE_SWAP_XBT_DATADIR`/`BLAKE_SWAP_BLAKE_DATADIR`,
`BLAKE_SWAP_BTC_CLI`, `BLAKE_SWAP_BTC_DATADIR`.

If a node's RPC is busy (IBD, reindex, or a large `gettxout` backlog), the probe
reports it as unavailable and still reports the other chain. Increase
`--timeout` for a slow node.

## Report

For each chain:

```text
mempool: size, bytes, maxmempool, mempoolminfee, fullrbf
transaction: txid, vsize, fee
  unified_inputs, legacy_inputs
  each input's signature type (0x21 witness, scriptSig legacy) and kind
  each input's unspent status on this chain and on the other chain
  shared_inputs: inputs also present in the other chain's UTXO set
  in_other_mempool: the same txid is in the other node's mempool
  other_testmempoolaccept: the other node's verdict on the raw transaction
```

## Reading the differential

| case | expected evidence |
|---|---|
| XBT tx, all inputs `0x21`, inputs shared/unspent on BTC | BTC `testmempoolaccept` rejects with a script/signature error; this is the signature differential |
| XBT tx, all inputs `0x21`, inputs XBT-only | BTC `testmempoolaccept` rejects `missing-inputs`; the signature cannot be reached, but the `0x21` types still identify the XBT-only spend |
| XBT tx with a native P2PKH input | that input has no witness; the XBT taker checks require every input, so it refuses the mixed transaction even if the input is XBT-native |
| BTC tx, legacy signatures, inputs shared | XBT `testmempoolaccept` may allow it; the BTC transaction is valid on both chains. The taker's XBT rule refuses it because it is not `0x21` |
| same txid in both mempools | the transaction is valid on both chains; not a safe XBT-only funding |

The probe reports facts; it does not decide whether a swap's funding is
acceptable. The taker rules are in `pkg/swap/unified.go` and the Start9
`swap_v2.py`; the CLI and worker enable them on mainnet.

## Mainnet status

The two mainnet nodes on this machine are XBT `~/.bitcoin` (RPC 8332) and BTC
`~/.bitcoin-core` (RPC 8432). Both were still in IBD when the probe was added,
and their RPCs were busy, so the first run correctly reported both as
unavailable. Run it again after the re-sync finishes.
