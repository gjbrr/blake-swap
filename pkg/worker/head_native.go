//go:build !js

package worker

import (
	"context"
	"fmt"

	"github.com/gjbrr/blake-swap/pkg/proto"
	"github.com/gjbrr/blake-swap/pkg/swap"
)

// buildHead exists only in the browser. A native process has the RPC node path
// and the CLI; refusing here keeps the two builds honest about which one can
// run a nostrino head.
func (d *engineDomain) buildHead(context.Context) (*swap.Engine, error) {
	return nil, fmt.Errorf("the head worker is only available in the browser wasm build")
}

// headSync is the browser's chain refresh; a native build has no head.
func (d *engineDomain) headSync(_ context.Context, request proto.Request) proto.Result {
	return failed(request.Command, fmt.Errorf("the head worker is only available in the browser wasm build"))
}

// headWalletStatus is the browser's wallet view; a native build has no head.
func (d *engineDomain) headWalletStatus(_ context.Context, request proto.Request) proto.Result {
	return failed(request.Command, fmt.Errorf("the head worker is only available in the browser wasm build"))
}

// headStatus is the browser's chain-tip read; a native build has no head.
func (d *engineDomain) headStatus(_ context.Context, request proto.Request) proto.Result {
	return failed(request.Command, fmt.Errorf("the head worker is only available in the browser wasm build"))
}
