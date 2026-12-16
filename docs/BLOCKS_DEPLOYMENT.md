# The block service, as deployed

Where the pieces are on the gateway host, and why each switch is set the way it is.

## Services

Two sidecars, one per chain, each following the same peer the gateway proxies:

```
nostrino-sidecar-btc    -peer 83.45.104.114:8333 -chain btc -tag btc -no-filters \
                        -relay wss://swaprelay.smesh.lol -data /var/lib/nostrino-sidecar-btc \
                        -block-listen 127.0.0.1:3351 -block-cache-bytes 21474836480 -poll 10s
nostrino-sidecar-blake  -peer 86.61.97.160:8333 -chain blake -tag blake -genesis \
                        -no-filters -no-headers -relay wss://swaprelay.smesh.lol \
                        -data /var/lib/nostrino-sidecar-blake \
                        -block-listen 127.0.0.1:3352 -block-cache-bytes 21474836480 -poll 10s
```

Both caches are 20 GiB and evict the oldest block first, so what stays is the newest 20 GiB,
which is where the requests are. `-poll 10s` is the cadence between a block appearing at the peer
and the relay having its header.

The three switches are not preferences, they are what the peers allow:

- `-no-filters` on both: neither peer serves BIP157 to this host. The Core peer (btc) does not
  advertise `NODE_COMPACT_FILTERS` and drops a `getcfilters` with EOF; the Knots peer (blake)
  advertises it but the filter path is not the one this deployment exercised. Filter batches on
  the relay still come from the sidecar that has an RPC node.
- `-genesis` on blake: the Knots peer answers nothing to a `getheaders` whose locator is the
  profile's checkpoint hash, and answers everything to a locator at genesis. That is a peer-side
  policy, and it is also why a wallet anchored at the checkpoint cannot take its xbt headers from
  that peer.
- `-no-headers` on blake: with the checkpoint locator refused and the genesis sync quadratic in
  the header store, that sidecar publishes blocks only. btc publishes both.

## The public address

`blocks.smesh.lol` is a Caddy site with one path prefix per chain:

```
blocks.smesh.lol {
	import compress
	import block_bots

	handle /btc/* {
		uri strip_prefix /btc
		reverse_proxy 127.0.0.1:3351
	}

	handle /blake/* {
		uri strip_prefix /blake
		reverse_proxy 127.0.0.1:3352
	}

	respond "not found" 404
}
```

The gateway announces those URLs per chain in its kind 30333 payload (`-blocks
btc=https://blocks.smesh.lol/btc -blocks blake=https://blocks.smesh.lol/blake`), and a client
reads them from the announcement it already follows.

## Relay policy

Kinds 3050 and 3051 are in the relay's kind whitelist and carry no author rule:

```json
{"kinds": [3050, 3051, 30333, 23196, 23197, 23198, ...],
 "default_policy": "allow"}
```

An earlier revision put the three sidecar and gateway keys in a per-kind `write_allow`, and
nothing could publish: orly's `write_allow` compares the NIP-42 *authenticated* pubkey, not the
event author, and the relay sends no AUTH challenge, so the list could never be satisfied. The
rule is gone. It costs nothing to drop: a client verifies a header against its own anchor and a
filter against the hash its header chain commits to, so an event from a stranger is refused on
verification, not on its author. The kinds stay whitelisted so the relay is not a general note
store.

Blossom is off on this relay: `ORLY_BLOSSOM_ENABLED=false` in `/etc/orly/swaprelay.env` and the
startup log carries `Blossom server is nil, routes not registered`. orly enables the blob store by
default, which turns any relay into an open upload target; the swap relay has no media to serve.
`/blossom` and `/<hash>` are answered by the web app's catch-all, not by a blob handler.

## Chain sources

The sidecar fills from one of two source classes, configured per unit:

- a full node's JSON-RPC (`-node`), the direct route when the node is reachable;
- a btcd-lite instance's HTTP chunk service (`-lite https://host`, repeatable and
  comma-separated): `/v1/status` for the tip, `/v1/chains/{chain}/{kind}/{from}-{to}` for chunk
  names, `/v1/chunks/{name}` for bytes. Headers are concatenated, filters and blocks are
  length-prefixed, which is the instance contract in `btcd-lite/docs/ARCHITECTURE.md`.

`-prefer-lite` puts the lite endpoints before a `-peer`; without it the peer is tried first.
The switch is not only at startup: every tip check is a health check. When the source in use
stops answering, it is closed and the next one opens, and the preferred source is tried again
thirty seconds after the last attempt, so an endpoint that comes back takes the sidecar back
with it. A peer dial is bounded at twenty seconds, because a dead peer is otherwise answered by
the kernel's SYN timeout. When every source is down the loop does not exit: it logs the failure,
saves it in the state and waits for the next poll. The fallback peer above is the old Start9
node, which is down today; it is listed so the sidecar leaves a dead lite endpoint as soon as one
is configured, and because that node could return.

That path was exercised on the deployment on 2026-12-11: with insurge.net pointed at loopback and
the sidecar's socket killed, the log read `chain source btcd-lite https://insurge.net failed`,
then `no chain source: ... peer ... i/o timeout; btcd-lite ...`, and after the block was lifted
`chain source: btcd-lite https://insurge.net` with publishing resumed. The BTC sidecar runs:

```
-lite https://insurge.net -prefer-lite -peer 83.45.104.114:8333 -chain btc -tag btc
```

and fills from the instance at insurge.net, which holds the BTC chain it pulled itself. The
BLAKE sidecar still follows a P2P peer: no btcd-lite instance holds xbt yet, and the flag is
there for when one does.

## Checking it

```
curl https://blocks.smesh.lol/btc/health      # {"cache_blocks":3,"cache_bytes":4993967,...}
curl -I https://blocks.smesh.lol/btc/block/btc/<hash>   # X-Block-Source: cache or node
journalctl -u nostrino-sidecar-btc -f         # "headers published to N"
```
