//go:build !js

package worker

import (
	"context"
	"fmt"

	"github.com/gjbrr/blake-swap/pkg/proto"
)

// headChainReset exists only in the browser: a host build has no head.
func (d *engineDomain) headChainReset(_ context.Context, request proto.Request) proto.Result {
	return failed(request.Command, fmt.Errorf("the head worker is only available in the browser wasm build"))
}
