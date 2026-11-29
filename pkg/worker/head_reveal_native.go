//go:build !js

package worker

import (
	"context"
	"fmt"

	"github.com/gjbrr/blake-swap/pkg/proto"
)

// headRevealSeed exists only in the browser: a host build has no head.
func (d *engineDomain) headRevealSeed(_ context.Context, request proto.Request) proto.Result {
	return failed(request.Command, fmt.Errorf("the head worker is only available in the browser wasm build"))
}
