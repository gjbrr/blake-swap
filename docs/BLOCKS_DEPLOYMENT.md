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

Kind 3051 is accepted from the sidecar keys beside kind 3050 in
`/etc/orly/swap-policy.json`. orly has no `require_auth` and no token bucket; the author list
is the whole rule:

```json
{"kinds": [3050, 3051],
 "write_allow": ["19f98b26…", "34b7bfa1…", "228947d7…"]}
```

## Checking it

```
curl https://blocks.smesh.lol/btc/health      # {"cache_blocks":3,"cache_bytes":4993967,...}
curl -I https://blocks.smesh.lol/btc/block/btc/<hash>   # X-Block-Source: cache or node
journalctl -u nostrino-sidecar-btc -f         # "headers published to N"
```
