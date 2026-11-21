//go:build !js

package worker

import (
	"context"
	"fmt"

	"github.com/gjbrr/blake-swap/pkg/swap"
)

// buildHead exists only in the browser. A native process has the RPC node path
// and the CLI; refusing here keeps the two builds honest about which one can
// run a nostrino head.
func (d *engineDomain) buildHead(context.Context) (*swap.Engine, error) {
	return nil, fmt.Errorf("the head worker is only available in the browser wasm build")
}
