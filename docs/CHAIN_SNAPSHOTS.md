# Chain snapshots, wallet snapshots, and the installable app

This document describes the three ways a browser participant's state now leaves
one browser and enters another, and what each one is allowed to contain.

## The three copies, and what is in each

| Copy | Contains | Private? | Where it is made |
|---|---|---|---|
| Vault backup | every sealed vault entry, **including the head wallet's documents** | yes: sealed with the passphrase | Settings → Vault backup → Export vault |
| Chain snapshot (one per chain) | headers, filter headers, compact filters, anchor | no: public chain data | Settings → Chain snapshots → Back up the BTC/BLAKE chain |
| OPFS mirror | the same chain snapshot, one file per chain | no | automatically, installed app only |

The separation is deliberate. A chain snapshot may be handed to anybody: the
blocks and filters are the same bytes any peer would serve, and every filter is
committed to by the filter-header chain the archive carries. A wallet snapshot
may not: its coin table says which outputs are yours, so it travels only inside
the vault backup, sealed with the passphrase.

## Chain snapshots, per chain

Each chain is separate because each chain has its own light-client store and its
own profile. `Back up the BTC chain` produces `regtest-btc-<tip>.chain`, a base64 text
file; the
BLAKE button produces `regtest-blake-<tip>.chain`. The file is the
`pkg/chainarchive` format: a versioned binary document with the anchor, the
serialized headers, the filter-header chain and the filters, size-checked at
every count before anything is allocated.

Restoring one:

1. the page reads the picked file as text: the snapshot file is base64 text
   (the page and worker speak JSON strings, and base64 is the only binary shape
   a string has);
2. the worker decodes it and **reads the chain name from the archive**, not from
   a page selection, so a BLAKE file cannot clear the BTC store;
3. the head is closed, the named chain's IndexedDB database is deleted, opened
   empty, and the snapshot is applied — every header link, every filter-header
   commitment and every filter hash is verified by the store's own `Put*`
   methods;
4. the head is rebuilt, so the next command answers from the restored chain.

The store is replaced rather than merged because a merge would have to prove the
two stores agree below the shorter tip. A snapshot that quietly kept a different
chain at height N would be worse than one that refused.

One property to know before sharing a snapshot: the compact filters in it
start where the *source* head's wallet started scanning, not at genesis. A
restored head whose wallet begins at or after that height gets everything it
needs. A wallet that must scan older history needs those filters too, and the
snapshot does not carry them; that head follows the chain from its own birthday
instead. The vault backup is what moves a wallet with its coins, and it is the
one that avoids the rescan.

Sizes are bounded: a snapshot may be up to 96 MiB of base64 text (about 72 MiB of
archive). That is generous for the chains a swap wallet scans and finite, which
is what a file read from disk needs to be.

## The wallet store in the vault backup

Before this change the vault backup held the seed but not the coins: a restored
browser had to rescan its history, which is what made a restore look empty until
the scan finished. The export now also reads the head wallet's own IndexedDB
documents — the coin table, the scan position, the watch set and the HTLC scan
markers — and writes them into the vault as one sealed secret
(`head.wallet_snapshot`) before the backup is built. They are ciphertext in the
file, like every other entry.

On import, the documents are restored only when the wallet store is **empty**.
That is the whole safety property: a wallet this browser already has is newer
than any snapshot, and overwriting it would lose coins the snapshot predates. A
new browser gets its coins back immediately; an existing one keeps its own.

The rescan floor logic is unchanged and still applies when there is no snapshot:
a restored vault whose wallet really is empty scans from the swaps' creation
heights, not from today's tip.

## OPFS for the installed app

The files are written through `pkg/opfs`, the origin private filesystem wrapper
that works in both a window and a worker.

An installed app (display mode `standalone`) starts its worker with
`worker.js?storage=opfs`. The worker then keeps one snapshot per chain in the
Origin Private File System:

- `chain-btc.chain` and `chain-blake.chain`;
- written after an explicit Refresh (always) and by the background chain service
  (at most once per five minutes);
- read before the client connects when the IndexedDB store has **no anchor**. An
  empty store is seeded from the mirror; a store with an anchor is never
  replaced, because it is the authority.

What this fixes: losing the IndexedDB chain store no longer means downloading
the chain again; the installed app rebuilds it from OPFS and follows the chain
from there.

What this does not fix, stated plainly: **OPFS is origin storage too.** The
browser can evict it under the same quota pressure that evicts IndexedDB, and
`navigator.storage.persist()` is the browser's promise, not ours. The vault
export is the only copy that survives losing origin storage. The storage chip
reports what the browser answered; the Settings text says the same thing.

## Installable app

`web/manifest.webmanifest` declares a standalone app with 192 and 512 pixel
icons and a maskable variant; `web/sw.js` is a network-first service worker that
caches the shell and the two wasm modules and falls back to them offline. It is
registered after load, only in a secure context, and it never intercepts the node
proxy (`/rpc/`) or a non-GET request. Network-first is deliberate: `make wasm`
rewrites the modules, and a cache-first shell would serve the previous build's
protocol.

The Settings view offers the browser's install prompt when
`beforeinstallprompt` fires and shows `installed` in standalone mode. Installation
does not move or copy the vault: an installed app and a tab are the same origin
and therefore the same vault, wallet and chain stores — which is also why the
OPFS mirror is a recovery copy of the same data, not a second wallet.

## What to run

```bash
scripts/verify-chain-snapshot.py   # page-driven: backup, download, restore, OPFS mirror, manifest, SW
scripts/verify-mixed.py            # CLI on one side, browser UI on the other
scripts/verify-recovery.py         # vault export/import, now with the wallet snapshot
```

`scripts/verify-all.sh` includes the first two as `snapshot` and `mixed`.
