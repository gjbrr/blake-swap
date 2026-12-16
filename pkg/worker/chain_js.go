//go:build js && wasm

package worker

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"git.smesh.lol/nostrino/pkg/idbstore"

	"github.com/gjbrr/blake-swap/pkg/chainarchive"
	"github.com/gjbrr/blake-swap/pkg/opfs"
	"github.com/gjbrr/blake-swap/pkg/proto"
)

// maxChainArchiveText is the largest base64 snapshot the page will carry.
//
// The worker and the page speak JSON strings, so a binary archive has to be
// base64 in a string. The bound is the point where one command's answer would be
// larger than the wasm instance can comfortably hold twice (the string and its
// bytes). It is generous for the chains a swap wallet scans and finite, which is
// what a limit read from a file needs to be.
const maxChainArchiveText = 96 << 20

// restoreScratchSuffix names the database a restore validates into before the live store
// is deleted. IndexedDB cannot rename a database, so the scratch is a proof rather than a
// swap target: the snapshot has to commit there before the live store is touched.
const restoreScratchSuffix = "-restore"

// restoreScratchName is the scratch database for one chain's restore.
func restoreScratchName(chain string) string {
	return chainStoreDBName(chain) + restoreScratchSuffix
}

// chainBackup exports one chain's verified store as a file the page downloads.
//
// The snapshot is public data, so it is offered for sharing: another head that
// imports it starts at this tip instead of following the chain again. Nothing of
// the wallet's own state is in it.
func (d *engineDomain) chainBackup(ctx context.Context, request proto.Request) proto.Result {
	chain, err := chainArg(request)

	if err != nil {
		return failed(request.Command, err)
	}

	if _, err := d.build(ctx); err != nil {
		return failed(request.Command, err)
	}

	// The background service advances the store; holding headMu for the read
	// keeps a filter from appearing between the header pass and the filter pass.
	d.headMu.Lock()

	store, ok := d.headStores[chain].(*idbstore.Store)
	plan := d.head

	var snapshot *chainarchive.Snapshot

	if ok && plan != nil {
		snapshot, err = chainarchive.Capture(chain, plan.Network, store)
	}

	d.headMu.Unlock()

	if !ok || plan == nil {
		return failed(request.Command,
			fmt.Errorf("head %s: the chain store is not open", chain))
	}

	if err != nil {
		return failed(request.Command, err)
	}

	var encoded bytes.Buffer

	if err := snapshot.Encode(&encoded); err != nil {
		return failed(request.Command, err)
	}

	if encoded.Len() > maxChainArchiveText/4*3 {
		return failed(request.Command, fmt.Errorf(
			"the %s snapshot is %d bytes, more than the %d this page can carry",
			chain, encoded.Len(), maxChainArchiveText/4*3))
	}

	data := base64.StdEncoding.EncodeToString(encoded.Bytes())
	name := fmt.Sprintf("%s-%s-%d.chain", plan.Network, chain, snapshot.Tip())

	text := fmt.Sprintf("%s snapshot: %s, %d bytes (base64 %d)",
		strings.ToUpper(chain), snapshot.Counts(), encoded.Len(), len(data))

	return withView(proto.Result{Command: request.Command, OK: true, Text: text},
		proto.ChainArchiveView{
			Chain: chain, Name: name, Data: data,
			Counts: snapshot.Counts(), Bytes: encoded.Len(), Tip: snapshot.Tip(),
		})
}

// chainRestore replaces one chain's store with a snapshot.
//
// The archive names its own chain, and that is what is replaced: a person who
// picked a BLAKE snapshot must not have their BTC store deleted because the
// page's selected chain disagreed. The head is rebuilt afterwards so the next
// command answers from the restored chain, and a rebuild failure is reported as
// a note rather than as a failed restore: the data was applied.
func (d *engineDomain) chainRestore(ctx context.Context, request proto.Request) proto.Result {
	raw := strings.TrimSpace(request.Args["data"])

	if raw == "" {
		return failed(request.Command, errors.New("a chain snapshot is required"))
	}

	if len(raw) > maxChainArchiveText {
		return failed(request.Command, fmt.Errorf(
			"the snapshot text is %d bytes, more than the %d this page accepts",
			len(raw), maxChainArchiveText))
	}

	encoded, err := base64.StdEncoding.DecodeString(raw)

	if err != nil {
		return failed(request.Command, errors.New("the file is not a base64 chain snapshot"))
	}

	snapshot, err := chainarchive.Decode(bytes.NewReader(encoded))

	if err != nil {
		return failed(request.Command, err)
	}

	chain := snapshot.Chain

	if chain != "btc" && chain != "blake" {
		return failed(request.Command,
			fmt.Errorf("the snapshot names %q, not btc or blake", chain))
	}

	d.headMu.Lock()

	if d.head == nil {
		d.headMu.Unlock()

		return failed(request.Command,
			errors.New("configure the head before restoring a chain snapshot"))
	}

	// A snapshot's anchor replaces the profile's anchor. A mainnet archive
	// restored into a regtest head would be a different chain accepted as this
	// one, so the network is checked before the store is touched.
	//
	// An empty network never matches: an archive that names no network cannot be
	// shown to belong to this head, and the old check let it through and deleted
	// the live store before anything had proven the archive was this chain.
	headNetwork := d.head.Network

	if headNetwork == "" {
		d.headMu.Unlock()

		return failed(request.Command,
			errors.New("the head has no network, so a chain snapshot cannot be checked against it"))
	}

	if snapshot.Network == "" {
		d.headMu.Unlock()

		return failed(request.Command,
			errors.New("the snapshot names no network; a chain snapshot must name the network it was captured from"))
	}

	if snapshot.Network != headNetwork {
		d.headMu.Unlock()

		return failed(request.Command, fmt.Errorf(
			"the snapshot is for %s, not this head's %s",
			snapshot.Network, headNetwork))
	}

	// The live store is cleared before the copy in, so the snapshot has to be a chain
	// before anything is deleted. Apply proves the same thing as it writes, and by
	// then the old chain is gone.
	if err := snapshot.Verify(); err != nil {
		d.headMu.Unlock()

		return failed(request.Command, err)
	}

	// Closing first is what makes the delete possible: an IndexedDB delete waits
	// for an open connection, and a blocked delete would look like a hang.
	d.closeHeadLocked()
	d.headMu.Unlock()

	//
	// Apply the archive to a scratch database first, with the live store still open
	// nowhere and still present. The snapshot has to prove that it applies to an empty
	// store and that its whole transaction commits before the live store is deleted. A
	// crafted or truncated archive that failed Verify, or one that fails here, now costs
	// nothing; the only failure left after the live delete is the second Apply, which has
	// already been run once against the same archive.
	//
	scratchName := restoreScratchName(chain)

	if err := idbstore.Delete(ctx, scratchName); err != nil {
		return failed(request.Command,
			fmt.Errorf("clearing the %s scratch store: %w", chain, err))
	}

	scratch, err := idbstore.Open(ctx, idbstore.Config{DBName: scratchName, Chain: chain})

	if err != nil {
		return failed(request.Command,
			fmt.Errorf("opening the %s scratch store: %w", chain, err))
	}

	scratchErr := snapshot.Apply(scratch)

	if scratchErr == nil {
		scratchErr = scratch.Flush(ctx)
	}

	closeErr := scratch.Close(context.Background())

	if scratchErr != nil {
		_ = idbstore.Delete(context.Background(), scratchName)

		return failed(request.Command,
			fmt.Errorf("applying the %s snapshot to a scratch store: %w", chain, scratchErr))
	}

	if closeErr != nil {
		_ = idbstore.Delete(context.Background(), scratchName)

		return failed(request.Command,
			fmt.Errorf("closing the %s scratch store: %w", chain, closeErr))
	}

	if err := idbstore.Delete(ctx, scratchName); err != nil {
		return failed(request.Command,
			fmt.Errorf("clearing the %s scratch store: %w", chain, err))
	}

	// Nothing above deleted or wrote the live store. From here the snapshot is the data.
	if err := idbstore.Delete(ctx, chainStoreDBName(chain)); err != nil {
		return failed(request.Command, fmt.Errorf("clearing the %s store: %w", chain, err))
	}

	store, err := idbstore.Open(ctx, idbstore.Config{Chain: chain})

	if err != nil {
		return failed(request.Command, fmt.Errorf("opening the %s store: %w", chain, err))
	}

	applyErr := snapshot.Apply(store)

	if applyErr == nil {
		applyErr = store.Flush(ctx)
	}

	closeErr = store.Close(context.Background())

	if applyErr != nil {
		return failed(request.Command, fmt.Errorf("applying the %s snapshot: %w", chain, applyErr))
	}

	if closeErr != nil {
		return failed(request.Command, fmt.Errorf("closing the %s store: %w", chain, closeErr))
	}

	// The installed app's mirror is the restored archive itself, so a later
	// eviction of the live store restores the same data rather than an older copy.
	if opfsMirrorEnabled() {
		if err := opfs.Write(chainMirrorName(chain), encoded); err != nil {
			println("chain restore: the OPFS mirror was not written: " + err.Error())
		}
	}

	rebuilt := false
	note := "the head has been rebuilt"

	if _, err := d.build(ctx); err != nil {
		note = "rebuilding the head failed (" + err.Error() + "); press Connect to try again"
	} else {
		rebuilt = true
	}

	text := fmt.Sprintf("%s restored: %s; %s", strings.ToUpper(chain),
		snapshot.Counts(), note)

	return withView(proto.Result{Command: request.Command, OK: true, Text: text},
		proto.ChainRestoreView{
			Chain: chain, Counts: snapshot.Counts(), Tip: snapshot.Tip(),
			Bytes: len(encoded), Rebuilt: rebuilt,
		})
}

// chainArg reads and checks the chain name one snapshot command takes.
func chainArg(request proto.Request) (string, error) {
	chain := strings.ToLower(strings.TrimSpace(request.Args["chain"]))

	if chain != "btc" && chain != "blake" {
		return "", fmt.Errorf("a chain snapshot names btc or blake, not %q", chain)
	}

	return chain, nil
}
