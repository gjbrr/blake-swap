//go:build js && wasm

package worker

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"git.smesh.lol/nostrino/pkg/idbstore"

	"github.com/gjbrr/blake-swap/pkg/opfs"
	"github.com/gjbrr/blake-swap/pkg/proto"
)

// headChainReset deletes the head's chain stores.
//
// A store whose headers belong to another chain - a regtest store carried over under a
// mainnet plan, or a mirror restored from a different network - cannot be repaired by
// syncing: every header the gateway sends fails to connect to it, so the client refuses
// and the head can never build. The two are indistinguishable from the error alone, and
// the answer to both is the same: forget the chain and verify it again from the plan's
// checkpoint. The wallet's own state is not touched, so the same seed finds the same
// coins once the chain is re-read.
func (d *engineDomain) headChainReset(ctx context.Context, request proto.Request) proto.Result {
	names := []string{"btc", "blake"}

	if one := strings.TrimSpace(request.Args["chain"]); one != "" {
		//
		// The name reaches idbstore.Delete and opfs.Remove, where a "/" is an invalid
		// entry name and the JavaScript exception becomes a syscall/js panic that kills
		// the worker. chainArg is the check chain.backup already applies to the same
		// argument, so the accepted set is one definition.
		//
		chain, err := chainArg(request)

		if err != nil {
			return failed(request.Command, err)
		}

		names = []string{chain}
	}

	if d.head == nil {
		return failed(request.Command, fmt.Errorf("no head is configured"))
	}

	// The clients and stores must be closed before their databases are deleted, or the
	// open transaction keeps the deletion from completing.
	d.headMu.Lock()
	d.closeHeadLocked()
	d.headMu.Unlock()

	done := make([]string, 0, len(names))

	for _, name := range names {
		//
		// The chain store's database is "nostrino-<chain>", not "<chain>". Deleting the
		// short name silently deleted nothing and still returned success, so the same
		// store came back on the next build and the same header mismatch with it.
		//
		if err := idbstore.Delete(ctx, chainStoreDBName(name)); err != nil {
			return failed(request.Command, fmt.Errorf("head %s chain store: %w", name, err))
		}

		if err := d.removeChainMirror(name); err != nil {
			return failed(request.Command, fmt.Errorf("head %s mirror: %w", name, err))
		}

		done = append(done, name)
	}

	return proto.Result{
		Command: request.Command, OK: true,
		Text: "chain data cleared for " + joinWords(done) + "; press Connect head to verify it again",
	}
}

// joinWords renders a list for a sentence.
func joinWords(list []string) string {
	out := ""

	for index, item := range list {
		if index > 0 {
			out += ", "
		}

		out += item
	}

	return out
}

// removeChainMirror deletes the OPFS recovery copy of one chain, which would otherwise be
// seeded back into the store that was just cleared.
func (d *engineDomain) removeChainMirror(name string) error {
	return deleteChainMirror(name)
}

// chainStoreDBName is the database idbstore.Open uses for a chain.
//
// It mirrors idbstore's own default. Reading it from one place would be better, but the
// package keeps the name private, and a delete that asks for the wrong database succeeds
// while deleting nothing - the failure mode this constant exists to prevent.
func chainStoreDBName(chain string) string {
	return "nostrino-" + chain
}

// deleteChainMirror removes an installed app's recovery copy of one chain, which would
// otherwise be seeded straight back into a store that was just cleared.
func deleteChainMirror(name string) error {
	if !opfsMirrorEnabled() {
		return nil
	}

	if err := opfs.Remove(chainMirrorName(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	return nil
}
