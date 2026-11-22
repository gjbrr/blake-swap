//go:build js && wasm

package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"git.smesh.lol/nostrino/pkg/idbstore"
	"syscall/js"

	"github.com/gjbrr/blake-swap/pkg/chainarchive"
	"github.com/gjbrr/blake-swap/pkg/opfs"
)

// chainMirrorEvery is how often an installed app refreshes a chain's mirror.
//
// The mirror is a recovery copy, not the store the head reads: the live store is
// still IndexedDB, and a mirror written per block would spend the sync copying
// the chain it just verified. Five minutes bounds what a lost store costs to a
// handful of blocks, and every explicit refresh writes one immediately.
const chainMirrorEvery = 5 * time.Minute

// opfsMirrorEnabled reports whether this worker was started as the installed app.
//
// The page starts the worker with `?storage=opfs` in standalone display mode.
// The choice lives in the worker URL rather than a message because the first
// command may arrive before any handshake, and the backend must be decided before
// the first chain store opens.
func opfsMirrorEnabled() bool {
	search := js.Global().Get("location").Get("search")

	if search.Type() != js.TypeString || !opfs.Supported() {
		return false
	}

	for _, field := range strings.Split(strings.TrimPrefix(search.String(), "?"), "&") {
		if field == "storage=opfs" || field == "opfs=1" {
			return true
		}
	}

	return false
}

// chainMirrorName is the OPFS file holding one chain's snapshot.
func chainMirrorName(chain string) string {
	return "chain-" + chain + ".chain"
}

// restoreChainMirror seeds an empty chain store from the installed app's copy.
//
// It runs before the client connects. A store that already has an anchor has a
// chain of its own, and a snapshot is never allowed to replace it: the store is
// the authority, and a restore that quietly discarded newer headers would be a
// reorg the client did not verify.
func restoreChainMirror(ctx context.Context, chain string, store *idbstore.Store) error {
	if !opfsMirrorEnabled() {
		return nil
	}

	if _, ok := store.Anchor(); ok {
		return nil
	}

	data, err := opfs.Read(chainMirrorName(chain))

	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("head %s mirror: %w", chain, err)
	}

	snapshot, err := chainarchive.Decode(bytes.NewReader(data))

	if err != nil {
		// A corrupt mirror is not a reason to refuse a head: the live store is
		// empty and the chain can be followed again. Say so and continue.
		println("head " + chain + " mirror: ignoring an unreadable copy: " + err.Error())

		return nil
	}

	if snapshot.Chain != chain {
		println("head " + chain + " mirror: ignoring a " + snapshot.Chain + " snapshot")

		return nil
	}

	if err := snapshot.Apply(store); err != nil {
		println("head " + chain + " mirror: ignoring an invalid copy: " + err.Error())

		return nil
	}

	if err := store.Flush(ctx); err != nil {
		return fmt.Errorf("head %s mirror: %w", chain, err)
	}

	println(fmt.Sprintf("head %s mirror: restored %s from OPFS", chain, snapshot.Counts()))

	return nil
}

// saveChainMirror writes one chain's snapshot to OPFS for an installed app.
//
// The write is throttled unless forced. Capture takes the store's locks for each
// record, so a caller that holds headMu for a sync is not racing a rebuild; the
// snapshot is a set of individually consistent reads and the archive's own
// verifiers prove it when it is used.
func (d *engineDomain) saveChainMirror(
	chain, network string, store *idbstore.Store, force bool,
) {
	if !opfsMirrorEnabled() || store == nil {
		return
	}

	d.mirrorMu.Lock()

	if !force && time.Since(d.mirrorAt[chain]) < chainMirrorEvery {
		d.mirrorMu.Unlock()

		return
	}

	if d.mirrorAt == nil {
		d.mirrorAt = map[string]time.Time{}
	}

	d.mirrorAt[chain] = time.Now()
	d.mirrorMu.Unlock()

	println(fmt.Sprintf("head %s mirror: writing", chain))

	snapshot, err := chainarchive.Capture(chain, network, store)

	if err != nil {
		println("head " + chain + " mirror: " + err.Error())

		return
	}

	var encoded bytes.Buffer

	if err := snapshot.Encode(&encoded); err != nil {
		println("head " + chain + " mirror: " + err.Error())

		return
	}

	if err := opfs.Write(chainMirrorName(chain), encoded.Bytes()); err != nil {
		println("head " + chain + " mirror: " + err.Error())

		return
	}

	println(fmt.Sprintf("head %s mirror: saved %s to OPFS", chain, snapshot.Counts()))
}
