//go:build !js

package worker

import (
	"context"
	"errors"

	"github.com/gjbrr/blake-swap/pkg/proto"
)

// chainBackup and chainRestore are browser commands.
//
// The chain store they read is the wasm-only one. The native build has no head,
// so the commands are refused rather than silently absent from the dispatch; a
// test that drives the handler on the host sees the refusal, not a panic.
func (d *engineDomain) chainBackup(ctx context.Context, request proto.Request) proto.Result {
	return failed(request.Command, errors.New("chain snapshots are a browser command"))
}

func (d *engineDomain) chainRestore(ctx context.Context, request proto.Request) proto.Result {
	return failed(request.Command, errors.New("chain snapshots are a browser command"))
}
